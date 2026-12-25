// groups.js — плоский ListInfo[] → секции для UI.
//
// Чистая функция. Знает про поля ListInfo (group, type), но
// не про DOM и не про LuCI. Тестируется в Node.

export function groupLists(lists) {
    var buckets = Object.create(null);
    var groupOrder = [];

    lists.forEach(function (l) {
        var g = l.group || '';
        if (!buckets[g]) {
            buckets[g] = { ip: [], domain: [] };
            if (g) groupOrder.push(g);
        }
        var kind = l.type === 'domain' ? 'domain' : 'ip';
        buckets[g][kind].push(l);
    });

    // Порядок групп в UCI — от старых к новым. Пользователь
    // ожидает видеть свежее вверху, поэтому переворачиваем.
    groupOrder.reverse();

    var sections = groupOrder.map(function (g) {
        return {
            name: g,
            ip: buckets[g].ip,
            domain: buckets[g].domain,
        };
    });

    // Списки без группы — всегда в самом низу, одним блоком.
    if (buckets['']) {
        sections.push({
            name: '',
            ip: buckets[''].ip,
            domain: buckets[''].domain,
        });
    }

    return sections;
}

// planGroupOps turns a modal-groups draft into an ordered list of RPC
// mutations.
//
// Execution order:
//   1. deletes  — frees deleted group names and ungroups their lists
//   2. renames  — resolves chains/cycles (e.g. A<->B) via temporary names
//   3. creates  — can safely reuse names freed by deletes or renames
//   4. moves    — applies list membership changes against final names
export function planGroupOps(draft) {
    var creates = [];
    var renames = [];
    var moves = [];
    var deletes = [];

    var deletedOriginals = Object.create(null);
    var renameMap = Object.create(null);
    draft.groups.forEach(function (g) {
        if (g.deleted) {
            if (g.original !== null) {
                deletedOriginals[g.original] = true;
            }
            return;
        }
        if (g.original !== null && g.name !== g.original) {
            renameMap[g.original] = g.name;
        }
    });

    // Resolve rename order / cycles (e.g. A<->B) safely via a
    // temporary group name when a target name is currently held by
    // another active (non-deleted) group.
    var activeRenameTargets = Object.create(null);
    var remainingRenames = [];
    draft.groups.forEach(function (g) {
        if (g.deleted || g.original === null || g.name === g.original) return;
        remainingRenames.push({ from: g.original, to: g.name });
        activeRenameTargets[g.name] = true;
    });

    if (remainingRenames.length > 0) {
        var occupied = Object.create(null);
        draft.groups.forEach(function (g) {
            if (!g.deleted && g.original !== null) {
                occupied[g.original] = true;
            }
        });
        var staged = [];
        var tmpIdx = 0;
        function allocTmp() {
            var candidate;
            do {
                candidate = '__gmg_tmp_' + (tmpIdx++);
            } while (occupied[candidate] || activeRenameTargets[candidate]);
            occupied[candidate] = true;
            return candidate;
        }

        remainingRenames.forEach(function (r) {
            if (occupied[r.to] && r.to !== r.from) {
                var tmp = allocTmp();
                renames.push({
                    tag: 'group.set',
                    payload: { name: r.from, new_name: tmp },
                });
                staged.push({ from: tmp, to: r.to });
            } else {
                renames.push({
                    tag: 'group.set',
                    payload: { name: r.from, new_name: r.to },
                });
                delete occupied[r.from];
                occupied[r.to] = true;
            }
        });
        staged.forEach(function (r) {
            renames.push({
                tag: 'group.set',
                payload: { name: r.from, new_name: r.to },
            });
        });
    }

    draft.groups.forEach(function (g) {
        if (g.deleted && g.original !== null) {
            deletes.push({
                tag: 'group.delete',
                payload: { name: g.original },
            });
            return;
        }
        if (!g.deleted && g.original === null && g.name) {
            creates.push({
                tag: 'group.create',
                payload: { name: g.name },
            });
        }
    });

    var currentGroupOf = Object.create(null);
    draft.groups.forEach(function (g) {
        if (g.deleted) return;
        g.members.forEach(function (n) { currentGroupOf[n] = g.name; });
    });
    draft.ungrouped.members.forEach(function (n) {
        currentGroupOf[n] = '';
    });

    Object.keys(draft.listsByName).forEach(function (name) {
        var entry = draft.listsByName[name];
        var info = entry.info;
        var origWas = entry.originalGroup || '';
        // Deleted groups are removed first, which already ungroups their
        // former members on the backend. Treat them as ungrouped here so
        // recreating a deleted group name still moves lists into it when
        // requested, and leaving them ungrouped skips a redundant list.set.
        var was = deletedOriginals[origWas] ? '' : (renameMap[origWas] || origWas);
        var now = currentGroupOf[name] || '';
        if (was !== now) {
            moves.push({
                tag: 'list.set',
                payload: {
                    name: info.name,
                    enabled: !!info.enabled,
                    type: info.type || 'ip',
                    url: info.url || '',
                    path: info.path || '',
                    tag: info.tag || '',
                    interval: info.interval || 0,
                    output_type: info.output_type || 'dat',
                    timezone: info.timezone || '',
                    at: info.at || '',
                    group: now || '',
                },
            });
        }
    });

    return deletes.concat(renames, creates, moves);
}