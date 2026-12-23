package orch

import (
	"strconv"
	"time"

	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/uci"
)

// schedulerCaller identifies runs initiated by the scheduler.
//
// The caller appears in the audit trail: an operator scrolling
// through logread can tell at a glance whether a list was updated
// because a human pressed a button, or because the timer fired.
var schedulerCaller = wireframe.Caller{
	Transport: "internal",
	Identity: wireframe.Identity{
		CredKind:      "internal",
		PrincipalKind: "service",
		PrincipalID:   "scheduler",
	},
}

// scheduled pairs a deadline with a fingerprint of the fields
// that produced it.
//
// The fingerprint lets replan distinguish "nothing changed, keep
// the deadline" from "the user edited the schedule, recompute".
// Without it, replan would either reset every deadline on every
// reload (the original bug) or preserve every deadline even
// when the user just changed the interval (the second-order bug).
type scheduled struct {
	at  time.Time
	key string
}

// scheduleKey captures the fields that participate in
// nextRunTime. A change to any of them means the existing
// deadline is stale and must be recomputed.
//
// URL, path, output_type, tag, and name are deliberately not
// included: a list whose source moved still fires on the same
// schedule. Enabled is also not here — disabling a list removes
// it from the map entirely, so the transition enabled→disabled
// and back is handled by presence, not by the key.
func scheduleKey(l *uci.List) string {
	return l.At + "\x00" + l.Timezone + "\x00" + strconv.Itoa(l.Interval)
}

// StartScheduler launches the automatic update loop.
//
// The loop sleeps until the nearest deadline rather than waking on
// a fixed tick. Between deadlines it does no I/O and produces no
// log output: the previous design reloaded the configuration once
// a minute, which flooded the journal on a router whose lists
// change every few hours.
//
// A deadline may change for three reasons: the initial schedule
// is built here, a reload swaps in a new configuration and calls
// replan, or a run completes and moves its list's deadline
// forward. All three communicate with the loop through the wake
// channel.
//
// The scheduler goroutine is tracked by o.wg, so Wait() blocks
// until the loop exits. Without this, a shutdown that races with
// fireDue could let the loop call o.Update after Wait had
// already passed the WaitGroup — a formal violation of the
// sync.WaitGroup contract, even if harmless in practice.
func (o *Orch) StartScheduler() {
	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		defer logging.Recover(o.rootCtx)

		o.planInitial()

		for {
			delay := o.nextDelay()
			if delay < 0 {
				// No scheduled work. Wait for a wake or shutdown.
				select {
				case <-o.rootCtx.Done():
					logging.L.Debug("orch: scheduler stopped")
					return
				case <-o.wake:
					continue
				}
			}

			timer := time.NewTimer(delay)
			select {
			case <-o.rootCtx.Done():
				timer.Stop()
				logging.L.Debug("orch: scheduler stopped")
				return
			case <-timer.C:
				o.fireDue(time.Now())
			case <-o.wake:
				// Schedule changed; recompute on the next iteration.
				timer.Stop()
			}
		}
	}()
}

// planInitial builds the first deadline for every enabled list.
//
// Called once, from the scheduler goroutine, at daemon startup.
// This is the only place update_on_boot is honoured: it means
// "fire shortly after the process starts", not "fire shortly
// after every config reload". Reload goes through replan.
//
// Two modes:
//
//   - update_on_boot: each list is scheduled a few seconds after
//     startup, staggered by index so that all downloads do not
//     start at the same moment.
//
//   - otherwise: each list is scheduled one interval into the
//     future, computed from its own interval or the global default.
//
// A list with At set ("HH:MM" local time) is scheduled at that
// time of day regardless of update_on_boot; the point of At is
// precisely to run at a specific hour, and boot time is not it.
func (o *Orch) planInitial() {
	cfg := o.configSnapshot()
	if !cfg.AutoUpdate {
		logging.L.Debug("orch: auto_update disabled, scheduler idle")
		return
	}

	now := time.Now()

	o.muNext.Lock()
	defer o.muNext.Unlock()

	// Replace rather than merge: this is called once at startup
	// and wants a clean slate.
	o.next = make(map[string]scheduled, len(cfg.Lists))

	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		if !l.Enabled || l.Name == "" || l.URL == "" {
			continue
		}

		key := scheduleKey(l)
		var at time.Time

		switch {
		case l.At != "":
			at = nextRunTime(l, cfg, now)

		case cfg.UpdateOnBoot:
			at = now.Add(
				30*time.Second + time.Duration(i)*10*time.Second)

		default:
			at = nextRunTime(l, cfg, now)
		}

		o.next[l.Name] = scheduled{at: at, key: key}
	}

	logging.L.Info("orch: initial schedule set",
		"lists", len(o.next),
		"on_boot", cfg.UpdateOnBoot)
}

// fireDue queues every list whose deadline has passed, and drops
// from the schedule lists that are no longer in the configuration.
func (o *Orch) fireDue(now time.Time) {
	cfg := o.configSnapshot()
	if !cfg.AutoUpdate {
		return
	}

	alive := make(map[string]bool, len(cfg.Lists))
	var due []*uci.List

	o.muNext.Lock()
	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		alive[l.Name] = true

		if !l.Enabled || l.Name == "" || l.URL == "" {
			delete(o.next, l.Name)
			continue
		}

		s, ok := o.next[l.Name]
		if !ok {
			// A list appeared in the configuration after the
			// scheduler started, and replan has not run yet. Give
			// it a normal deadline rather than firing it now.
			o.next[l.Name] = scheduled{
				at:  nextRunTime(l, cfg, now),
				key: scheduleKey(l),
			}
			continue
		}
		if !s.at.After(now) {
			due = append(due, l)
		}
	}
	for name := range o.next {
		if !alive[name] {
			delete(o.next, name)
		}
	}
	o.muNext.Unlock()

	for _, l := range due {
		// Move the deadline forward before starting the run. If
		// the run fails, the next attempt happens one interval
		// later, not on every scheduler wake. A successful run
		// also sets the deadline via run's own setNext call, but
		// setting it here first means a crash between the two
		// does not cause an immediate retry.
		o.setNext(l.Name, nextRunTime(l, cfg, now), scheduleKey(l))
		o.Update(schedulerCaller, l.Name)
	}
}

// nextDelay returns the time until the earliest deadline.
//
// A negative value means the schedule is empty: no list has a
// pending deadline, and the loop should wait for a wake signal.
//
// A past deadline (not an empty schedule) is returned as zero.
// This distinction matters: the loop treats negative as "wait
// for a signal" and zero as "fire now". Conflating them — as an
// earlier version did by returning time.Until(min)
// unconditionally — meant an overdue list could sit unserved
// until the next unrelated wake arrived.
func (o *Orch) nextDelay() time.Duration {
	o.muNext.Lock()
	defer o.muNext.Unlock()

	if len(o.next) == 0 {
		return -1
	}

	var min time.Time
	for _, s := range o.next {
		if min.IsZero() || s.at.Before(min) {
			min = s.at
		}
	}

	d := time.Until(min)
	if d < 0 {
		return 0
	}
	return d
}

// setNext records the next deadline for a list along with the
// fingerprint of the fields that produced it.
//
// The map is updated before the wake signal is sent, so that a
// dropped signal — the wake channel has capacity one — cannot
// leave the loop sleeping on a stale deadline. The signal is a
// hint, not a delta: the loop rereads the whole schedule after
// every wake.
func (o *Orch) setNext(name string, at time.Time, key string) {
	o.muNext.Lock()
	o.next[name] = scheduled{at: at, key: key}
	o.muNext.Unlock()

	// The new deadline may be earlier than the one the loop is
	// currently sleeping on.
	o.wakeScheduler()
}

// replan rebuilds the schedule after a configuration reload.
//
// Per list:
//
//   - removed or disabled → dropped from the schedule;
//   - unchanged fingerprint → deadline preserved;
//   - new list, or fingerprint changed → deadline recomputed
//     from the current moment.
//
// update_on_boot is not honoured here: it is a startup-time
// decision, not a reload-time one. Honouring it in replan would
// reset every list's schedule to "30 seconds from now" on every
// UI edit, which is the bug this function was written to fix.
func (o *Orch) replan() {
	cfg := o.configSnapshot()
	if !cfg.AutoUpdate {
		return
	}

	now := time.Now()

	o.muNext.Lock()
	defer o.muNext.Unlock()

	if o.next == nil {
		o.next = make(map[string]scheduled, len(cfg.Lists))
	}

	alive := make(map[string]bool, len(cfg.Lists))

	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		if !l.Enabled || l.Name == "" || l.URL == "" {
			delete(o.next, l.Name)
			continue
		}

		alive[l.Name] = true
		key := scheduleKey(l)

		if prev, ok := o.next[l.Name]; ok && prev.key == key {
			// Schedule inputs unchanged — keep the deadline.
			// This is the ordinary reload case: a new list was
			// added elsewhere, or an unrelated list was edited.
			continue
		}

		// New list, or the user changed interval/at/timezone.
		// Recompute from now: "from this moment, fire again in
		// interval minutes" is what a user editing the field
		// expects, regardless of where the old deadline was.
		o.next[l.Name] = scheduled{
			at:  nextRunTime(l, cfg, now),
			key: key,
		}
	}

	for name := range o.next {
		if !alive[name] {
			delete(o.next, name)
		}
	}

	logging.L.Info("orch: schedule replanned",
		"lists", len(o.next))
}

// Replan is the exported form of replan, for callers outside the
// package that know the schedule is stale.
func (o *Orch) Replan() {
	o.replan()
}

// wakeScheduler nudges the scheduler loop to recompute its delay.
//
// Non-blocking: the wake channel has capacity one, and if a signal
// is already pending, this one is redundant. The loop rereads the
// whole schedule on every wake, so a dropped signal costs nothing
// — the change that triggered it is already visible in o.next,
// because setNext writes the map before signalling.
func (o *Orch) wakeScheduler() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// nextRunTime computes the next scheduled run for one list.
//
// Two modes:
//
//   - If the list has At set ("HH:MM"), the run happens once a day
//     at that local time, in the list's own timezone. If today's
//     occurrence has already passed, tomorrow's is used.
//
//   - Otherwise the run happens one interval from now, where the
//     interval is the list's own or the global default, in minutes.
//
// The timezone comes from the list, which applyDefaults has
// already resolved against the global timezone and the system
// zonename. A timezone that fails to load here would mean the
// config was mutated after parsing, so UTC is used and the
// problem is logged rather than propagated.
func nextRunTime(l *uci.List, cfg *uci.Config, now time.Time) time.Time {
	if l.At != "" {
		loc, err := time.LoadLocation(l.Timezone)
		if err != nil {
			logging.L.Warn("orch: bad timezone, falling back to UTC",
				"list", l.Name,
				"timezone", l.Timezone,
				"err", err)
			loc = time.UTC
		}
		hhmm, err := time.Parse("15:04", l.At)
		if err != nil {
			// The parser validated the format at load time; an
			// error here means the config was mutated after
			// parsing. Fall through to the interval branch rather
			// than crashing.
			logging.L.Warn("orch: bad at value, falling back to interval",
				"list", l.Name, "at", l.At, "err", err)
		} else {
			local := now.In(loc)
			target := time.Date(
				local.Year(), local.Month(), local.Day(),
				hhmm.Hour(), hhmm.Minute(), 0, 0,
				loc,
			)
			if !target.After(now) {
				target = target.AddDate(0, 0, 1)
			}
			return target
		}
	}

	m := l.Interval
	if m <= 0 {
		m = cfg.UpdateInterval
	}
	if m <= 0 {
		m = 1440
	}
	return now.Add(time.Duration(m) * time.Minute)
}