// ui/about.js — страница About: версия, автопроверка обновлений и статус демона.

import { h } from './h.js';

var REPO_URL = 'https://github.com/worm-in-concrete/getmygeo';
var ISSUES_URL = 'https://github.com/worm-in-concrete/getmygeo/issues';
var POLL_INTERVAL_MS = 60000;
var SVG_NS = 'http://www.w3.org/2000/svg';

function tr(s) {
    return typeof _ === 'function' ? _(s) : s;
}

function safeGithubHref(raw, fallback) {
    var s = String(raw || '').trim();
    if (s.indexOf(REPO_URL) === 0) return s;
    return fallback;
}

function formatVerDisplay(raw) {
    var s = String(raw || '').trim();
    if (!s) return '';
    return /^\d/.test(s) ? ('v' + s) : s;
}

function unwrapData(resp) {
    if (resp && resp.ok === false) {
        throw new Error(resp.error || tr('Request failed'));
    }
    return resp && resp.data ? resp.data : resp;
}

function formatUptime(seconds) {
    if (typeof seconds !== 'number' || !isFinite(seconds) || seconds < 0) return '—';
    var s = Math.floor(seconds);
    var d = Math.floor(s / 86400);
    s %= 86400;
    var hr = Math.floor(s / 3600);
    s %= 3600;
    var m = Math.floor(s / 60);
    var sec = s % 60;
    var parts = [];
    if (d > 0) parts.push(d + 'd');
    if (hr > 0 || d > 0) parts.push(hr + 'h');
    if (m > 0 || hr > 0 || d > 0) parts.push(m + 'm');
    parts.push(sec + 's');
    return parts.join(' ');
}

function formatClock(date) {
    try {
        return date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    } catch (e) {
        return date.toTimeString().slice(0, 8);
    }
}

function makeSvgIcon(kind) {
    var svg = document.createElementNS(SVG_NS, 'svg');
    svg.setAttribute('viewBox', '0 0 16 16');
    svg.setAttribute('width', '15');
    svg.setAttribute('height', '15');
    svg.setAttribute('fill', 'currentColor');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('class', 'gmg-about__icon');

    if (kind === 'github') {
        var p = document.createElementNS(SVG_NS, 'path');
        p.setAttribute('d', 'M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27s1.36.09 2 .27c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8Z');
        svg.appendChild(p);
        return svg;
    }

    var p1 = document.createElementNS(SVG_NS, 'path');
    p1.setAttribute('d', 'M8 9.5a1.5 1.5 0 1 0 0-3 1.5 1.5 0 0 0 0 3Z');
    var p2 = document.createElementNS(SVG_NS, 'path');
    p2.setAttribute('d', 'M8 0a8 8 0 1 1 0 16A8 8 0 0 1 8 0ZM1.5 8a6.5 6.5 0 1 0 13 0 6.5 6.5 0 0 0-13 0Z');
    svg.appendChild(p1);
    svg.appendChild(p2);
    return svg;
}

function makeExtLink(href, label, iconKind) {
    var a = document.createElement('a');
    a.className = 'cbi-button gmg-btn gmg-about__ext';
    a.setAttribute('href', href);
    a.setAttribute('target', '_blank');
    a.setAttribute('rel', 'noopener noreferrer');
    a.appendChild(makeSvgIcon(iconKind));
    a.appendChild(h('span', {}, label));
    return a;
}

export function renderPage(opts) {
    var o = opts || {};
    var vData = o.version && o.version.data ? o.version.data : o.version;
    var repoUrl = safeGithubHref(vData && vData.repo_url, REPO_URL);
    var issuesUrl = safeGithubHref(vData && vData.issues_url, ISSUES_URL);

    // ─── Version & automatic update check ───────────────────────
    var verRows = [];
    if (o.versionError) {
        verRows.push({ label: tr('Version'), value: tr('Unavailable: ') + o.versionError, err: true });
    } else if (vData && typeof vData === 'object') {
        var verStr = formatVerDisplay(vData.version) || tr('Unknown');
        verRows.push({ label: tr('Version'), value: verStr, mono: true });
        if (vData.commit && vData.commit !== 'none') {
            verRows.push({ label: tr('Commit'), value: String(vData.commit), mono: true });
        }
        if (vData.date && vData.date !== 'unknown') {
            verRows.push({ label: tr('Built'), value: String(vData.date), mono: true });
        }
        var runtimeParts = [];
        if (vData.go) runtimeParts.push(vData.go);
        if (vData.os || vData.arch) {
            runtimeParts.push([vData.os, vData.arch].filter(Boolean).join('/'));
        }
        if (runtimeParts.length > 0) {
            verRows.push({ label: tr('Runtime'), value: runtimeParts.join(' · '), mono: true });
        }
    } else {
        verRows.push({ label: tr('Version'), value: tr('Unavailable'), err: true });
    }

    var verGrid = h('div', { 'class': 'gmg-about__kv' }, verRows.map(function (row) {
        return h('div', { 'class': 'gmg-about__kv-item' }, [
            h('div', { 'class': 'gmg-about__kv-label' }, row.label),
            h('div', {
                'class': 'gmg-about__kv-val' +
                    (row.mono ? ' gmg-about__mono' : '') +
                    (row.err ? ' gmg-about__text--err' : ''),
            }, row.value),
        ]);
    }));

    var updateBadgeEl = h('span', { 'class': 'gmg-about__badge' }, tr('Checking…'));
    var updateMsgEl = h('div', { 'class': 'gmg-about__update-msg' }, tr('Checking GitHub Releases…'));
    var updateTimeEl = h('span', { 'class': 'gmg-about__time' }, '');
    var updateBannerEl = h('div', { 'class': 'gmg-about__banner' }, [
        h('div', { 'class': 'gmg-about__banner-left' }, [
            updateBadgeEl,
            updateMsgEl,
        ]),
        updateTimeEl,
    ]);

    var updateChecking = false;
    var lastUpdateAt = 0;
    var pollTimer = null;

    function applyUpdateResult(d) {
        updateMsgEl.textContent = '';
        updateBannerEl.className = 'gmg-about__banner';

        var appendReleaseLink = function (href, label, asButton) {
            var safe = safeGithubHref(href, '');
            if (!safe) return;
            var a = document.createElement('a');
            a.className = asButton ? 'gmg-about__link-btn' : 'gmg-about__link';
            a.setAttribute('href', safe);
            a.setAttribute('target', '_blank');
            a.setAttribute('rel', 'noopener noreferrer');
            a.textContent = label;
            updateMsgEl.appendChild(a);
        };

        var latestStr = formatVerDisplay(d.latest);
        var currentStr = formatVerDisplay(d.current);
        var isPre = !!d.is_prerelease;

        if (d.no_releases) {
            updateBadgeEl.className = 'gmg-about__badge';
            updateBadgeEl.textContent = tr('No releases');
            updateMsgEl.textContent = tr('No GitHub releases published yet.');
        } else if (d.is_dev) {
            updateBannerEl.classList.add('gmg-about__banner--warn');
            updateBadgeEl.className = 'gmg-about__badge gmg-about__badge--warn';
            updateBadgeEl.textContent = tr('Dev build');
            updateMsgEl.textContent = tr('Development build') + (latestStr ? ' · ' + (isPre ? tr('latest pre-release: ') : tr('latest release: ')) + latestStr : '') + '.';
            appendReleaseLink(d.release_url, isPre ? tr('View pre-release') : tr('View release'));
        } else if (d.update_available) {
            updateBannerEl.classList.add('gmg-about__banner--warn');
            updateBadgeEl.className = 'gmg-about__badge gmg-about__badge--warn';
            updateBadgeEl.textContent = isPre ? tr('Pre-release') : tr('Outdated');
            updateMsgEl.appendChild(h('span', { 'class': 'gmg-about__ver-diff' }, (currentStr || '?') + ' → ' + (latestStr || '?')));
            updateMsgEl.appendChild(h('span', {}, isPre
                ? tr('New pre-release is available. Warning: this is a pre-release build.')
                : tr('New release is available.')));
            appendReleaseLink(d.release_url, isPre ? tr('Download pre-release') : tr('Download release'), true);
        } else {
            updateBannerEl.classList.add('gmg-about__banner--ok');
            updateBadgeEl.className = 'gmg-about__badge gmg-about__badge--ok';
            updateBadgeEl.textContent = tr('Up to date');
            updateMsgEl.textContent = (isPre ? tr('You are running the latest pre-release') : tr('You are running the latest release')) + (latestStr ? ' (' + latestStr + ')' : '') + '.';
        }
        updateTimeEl.textContent = formatClock(new Date());
    }

    function runUpdateCheck() {
        if (updateChecking || typeof o.onCheckUpdate !== 'function') return;
        updateChecking = true;
        lastUpdateAt = Date.now();
        Promise.resolve()
            .then(function () { return o.onCheckUpdate(); })
            .then(function (resp) {
                var d = unwrapData(resp);
                if (!d || typeof d !== 'object') throw new Error(tr('Empty response'));
                applyUpdateResult(d);
            })
            .catch(function (err) {
                updateBannerEl.className = 'gmg-about__banner gmg-about__banner--err';
                updateBadgeEl.className = 'gmg-about__badge gmg-about__badge--err';
                updateBadgeEl.textContent = tr('Check failed');
                updateMsgEl.textContent = tr('Automatic update check failed: ') + ((err && err.message) || String(err));
                updateTimeEl.textContent = formatClock(new Date());
            })
            .then(function () {
                updateChecking = false;
            });
    }

    // ─── Daemon status & Check button ───────────────────────────
    var daemonBadgeEl = h('span', { 'class': 'gmg-about__badge' }, tr('Unknown'));
    var daemonBodyEl = h('div', { 'class': 'gmg-about__daemon-body' });
    var daemonChecking = false;

    function renderDaemonStatus(checkRes, statsRes, errMsg) {
        daemonBodyEl.textContent = '';

        if (errMsg) {
            daemonBadgeEl.className = 'gmg-about__badge gmg-about__badge--err';
            daemonBadgeEl.textContent = tr('Offline');
            daemonBodyEl.appendChild(h('div', { 'class': 'gmg-about__text--err' }, tr('Daemon check failed: ') + errMsg));
            return;
        }

        var chk = null;
        var st = null;
        try { if (checkRes) chk = unwrapData(checkRes); } catch (e) { errMsg = e.message; }
        try { if (statsRes) st = unwrapData(statsRes); } catch (e2) { if (!errMsg) errMsg = e2.message; }

        if (errMsg && !chk && !st) {
            daemonBadgeEl.className = 'gmg-about__badge gmg-about__badge--err';
            daemonBadgeEl.textContent = tr('Error');
            daemonBodyEl.appendChild(h('div', { 'class': 'gmg-about__text--err' }, errMsg));
            return;
        }

        var warnings = (chk && Array.isArray(chk.warnings)) ? chk.warnings : [];
        if (warnings.length > 0) {
            daemonBadgeEl.className = 'gmg-about__badge gmg-about__badge--warn';
            daemonBadgeEl.textContent = tr('Warnings (') + warnings.length + ')';
        } else {
            daemonBadgeEl.className = 'gmg-about__badge gmg-about__badge--ok';
            daemonBadgeEl.textContent = tr('Running');
        }

        var rows = [];
        if (st && typeof st.uptime === 'number') {
            rows.push({ label: tr('Uptime'), value: formatUptime(st.uptime), mono: true });
        }
        if (chk && typeof chk.lists === 'number') {
            rows.push({ label: tr('Configured lists'), value: String(chk.lists), mono: true });
        }
        if (st && typeof st.goroutines === 'number') {
            rows.push({ label: tr('Goroutines'), value: String(st.goroutines), mono: true });
        }
        if (chk && chk.timezone) {
            rows.push({ label: tr('Timezone'), value: String(chk.timezone), mono: true });
        }
        if (chk && chk.config_path) {
            rows.push({ label: tr('Config path'), value: String(chk.config_path), mono: true, wide: true });
        }
        var mods = (chk && Array.isArray(chk.modules) && chk.modules.length > 0)
            ? chk.modules
            : (st && Array.isArray(st.modules) ? st.modules : []);
        if (mods.length > 0) {
            rows.push({ label: tr('Modules'), value: mods.join(', '), mono: true, wide: true });
        }

        daemonBodyEl.appendChild(h('div', { 'class': 'gmg-about__kv' }, rows.map(function (row) {
            return h('div', {
                'class': 'gmg-about__kv-item' + (row.wide ? ' gmg-about__kv-item--wide' : ''),
            }, [
                h('div', { 'class': 'gmg-about__kv-label' }, row.label),
                h('div', { 'class': 'gmg-about__kv-val' + (row.mono ? ' gmg-about__mono' : '') }, row.value),
            ]);
        })));

        if (warnings.length > 0) {
            daemonBodyEl.appendChild(h('ul', { 'class': 'gmg-about__warnings' }, warnings.map(function (w) {
                return h('li', {}, String(w));
            })));
        }
    }

    var checkDaemonBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button cbi-button-apply gmg-btn',
        'onclick': function () { runDaemonCheck(); },
    }, tr('Check'));

    function runDaemonCheck() {
        if (daemonChecking || typeof o.onCheckDaemon !== 'function') return;
        daemonChecking = true;
        checkDaemonBtn.disabled = true;
        checkDaemonBtn.textContent = tr('Checking…');
        Promise.resolve()
            .then(function () { return o.onCheckDaemon(); })
            .then(function (res) {
                var chk = res && res.check ? res.check : null;
                var st = res && res.stats ? res.stats : null;
                renderDaemonStatus(chk, st, res && res.error ? res.error : '');
            })
            .catch(function (err) {
                renderDaemonStatus(null, null, (err && err.message) || String(err));
            })
            .then(function () {
                daemonChecking = false;
                checkDaemonBtn.disabled = false;
                checkDaemonBtn.textContent = tr('Check');
            });
    }

    renderDaemonStatus(o.daemonCheck, o.daemonStats, o.daemonError || '');

    var root = h('div', { 'class': 'gmg-page gmg-about-page' }, [
        h('div', { 'class': 'gmg-page__head' }, [
            h('h2', { 'class': 'gmg-page__title' }, tr('About')),
            h('div', { 'class': 'gmg-about__btns' }, [
                makeExtLink(repoUrl, 'GitHub', 'github'),
                makeExtLink(issuesUrl, 'Issues', 'issues'),
            ]),
        ]),
        h('div', { 'class': 'gmg-sections' }, [
            h('section', { 'class': 'gmg-section' }, [
                h('div', { 'class': 'gmg-section__head gmg-section__head--row' }, [
                    h('span', { 'class': 'gmg-section__title' }, tr('Binary & Updates')),
                    h('span', { 'class': 'gmg-about__auto-note' }, tr('Auto-checked every minute while active')),
                ]),
                h('div', { 'class': 'gmg-about__card' }, [
                    verGrid,
                    typeof o.onCheckUpdate === 'function'
                        ? h('div', { 'class': 'gmg-about__update-wrap' }, [updateBannerEl])
                        : null,
                ]),
            ]),
            h('section', { 'class': 'gmg-section' }, [
                h('div', { 'class': 'gmg-section__head gmg-section__head--row' }, [
                    h('span', { 'class': 'gmg-section__title' }, tr('Daemon status')),
                    h('div', { 'class': 'gmg-about__head-right' }, [
                        daemonBadgeEl,
                        typeof o.onCheckDaemon === 'function' ? checkDaemonBtn : null,
                    ]),
                ]),
                h('div', { 'class': 'gmg-about__card' }, [
                    daemonBodyEl,
                ]),
            ]),
        ]),
    ]);

    function stopPoll() {
        if (pollTimer !== null) {
            clearInterval(pollTimer);
            pollTimer = null;
        }
    }

    function startPoll() {
        stopPoll();
        if (typeof o.onCheckUpdate !== 'function') return;
        pollTimer = setInterval(function () {
            if (!root.isConnected) {
                stopPoll();
                if (typeof document !== 'undefined') {
                    document.removeEventListener('visibilitychange', onVisibility);
                }
                return;
            }
            if (typeof document === 'undefined' || document.visibilityState === 'visible') {
                runUpdateCheck();
            }
        }, POLL_INTERVAL_MS);
    }

    function onVisibility() {
        if (!root.isConnected) {
            stopPoll();
            document.removeEventListener('visibilitychange', onVisibility);
            return;
        }
        if (document.visibilityState === 'visible') {
            if (Date.now() - lastUpdateAt >= POLL_INTERVAL_MS) {
                runUpdateCheck();
            }
            startPoll();
        } else {
            stopPoll();
        }
    }

    if (typeof o.onCheckUpdate === 'function') {
        if (typeof document === 'undefined' || document.visibilityState !== 'hidden') {
            runUpdateCheck();
            startPoll();
        }
        if (typeof document !== 'undefined') {
            document.addEventListener('visibilitychange', onVisibility);
        }
    }

    return root;
}
