// ui/inspect.js — страница инспекции .dat списков (чистый DOM через h()).
//
// Не знает про LuCI, ubus и UCI. Данные и запросы передаются через:
//   lists          — массив объектов list.all
//   initialList    — необязательное имя списка для автовыбора
//   onInspect(name)— вызывает list.inspect
//   onPreviewTag(name, tag, limit) — вызывает list.inspect_tag

import { h } from './h.js';

var PAGE_STEP = 250;

function tr(s) {
    return typeof _ === 'function' ? _(s) : s;
}

function fmtNum(n) {
    if (typeof n !== 'number' || !isFinite(n)) return '—';
    try {
        return n.toLocaleString();
    } catch (e) {
        return String(n);
    }
}

function fmtBytes(n) {
    if (typeof n !== 'number' || !isFinite(n) || n <= 0) return '—';
    if (n < 1024) return n + ' B';
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KiB';
    return (n / (1024 * 1024)).toFixed(2) + ' MiB';
}

function unwrapData(resp) {
    if (resp && resp.ok === false) {
        throw new Error(resp.error || tr('Request failed'));
    }
    return resp && resp.data ? resp.data : resp;
}

function normalizeSections(data) {
    if (data && Array.isArray(data.sections) && data.sections.length > 0) {
        return data.sections.map(function (s) {
            return {
                tag: String(s.tag || '').toUpperCase(),
                count: typeof s.count === 'number' ? s.count : null,
                length: typeof s.length === 'number' ? s.length : null,
            };
        }).filter(function (s) { return s.tag !== ''; });
    }
    if (data && Array.isArray(data.tags)) {
        return data.tags.map(function (t) {
            return {
                tag: String(t || '').toUpperCase(),
                count: null,
                length: null,
            };
        }).filter(function (s) { return s.tag !== ''; });
    }
    return [];
}

function copyText(text) {
    if (!text) return Promise.resolve(false);
    if (navigator && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
        return navigator.clipboard.writeText(text).then(function () {
            return true;
        }).catch(function () {
            return fallbackCopy(text);
        });
    }
    return Promise.resolve(fallbackCopy(text));
}

function fallbackCopy(text) {
    try {
        var ta = document.createElement('textarea');
        ta.value = text;
        ta.setAttribute('readonly', 'readonly');
        ta.style.position = 'fixed';
        ta.style.left = '-9999px';
        document.body.appendChild(ta);
        ta.select();
        var ok = document.execCommand('copy');
        document.body.removeChild(ta);
        return !!ok;
    } catch (e) {
        return false;
    }
}

export function renderPage(opts) {
    var o = opts || {};
    var allLists = Array.isArray(o.lists) ? o.lists.slice() : [];
    var datLists = allLists.filter(function (l) {
        return !l.output_type || l.output_type === 'dat';
    });

    var state = {
        listName: '',
        loading: false,
        format: '',
        sourceSize: 0,
        sections: [],
        totalRules: 0,
        hasStats: false,
        search: '',
        sortBy: 'tag',
        sortDir: 'asc',
        onlySelected: false,
        visibleLimit: PAGE_STEP,
        selected: [],       // ordered array of uppercase tags
        selectedSet: {},    // map tag -> true
        delim: 'comma',     // 'comma' | 'space' | 'newline'
        sortSelected: false,
        sideTab: 'selection', // 'selection' | 'preview'
        previewTag: '',
        previewLoading: false,
        previewError: '',
        previewTotal: 0,
        previewTruncated: false,
        previewLines: [],
        previewFilter: '',
    };

    var statusEl = h('div', { 'class': 'gmg-config__status', 'style': 'display:none;' });
    function showStatus(msg, kind) {
        if (!msg) {
            statusEl.style.display = 'none';
            statusEl.textContent = '';
            statusEl.className = 'gmg-config__status';
            return;
        }
        statusEl.textContent = msg;
        statusEl.className = 'gmg-config__status gmg-config__status--' + (kind || 'ok');
        statusEl.style.display = '';
    }

    var summaryEl = h('div', { 'class': 'gmg-inspect__summary' });
    var countBadgeEl = h('span', { 'class': 'gmg-inspect__count' });
    var tbodyEl = h('tbody');
    var tableWrapEl = h('div', { 'class': 'gmg-inspect__table-wrap' });
    var footerEl = h('div', { 'class': 'gmg-inspect__table-footer' });
    var sideBodyEl = h('div', { 'class': 'gmg-inspect-side__body' });
    var selTabBtn;
    var prevTabBtn;
    var sortBtns = {};
    var onlySelBtn;
    var refreshBtn;

    // ─── Helpers ───────────────────────────────────────────────

    function getFilteredRows() {
        var q = state.search.trim().toUpperCase();
        var rows = state.sections.filter(function (sec) {
            if (state.onlySelected && !state.selectedSet[sec.tag]) return false;
            if (q && sec.tag.indexOf(q) < 0) return false;
            return true;
        });
        var dir = state.sortDir === 'asc' ? 1 : -1;
        rows.sort(function (a, b) {
            if (state.sortBy === 'count') {
                var ac = a.count === null ? -1 : a.count;
                var bc = b.count === null ? -1 : b.count;
                if (ac !== bc) return (ac - bc) * dir;
            } else if (state.sortBy === 'length') {
                var al = a.length === null ? -1 : a.length;
                var bl = b.length === null ? -1 : b.length;
                if (al !== bl) return (al - bl) * dir;
            }
            if (a.tag < b.tag) return -1 * (state.sortBy === 'tag' ? dir : -1);
            if (a.tag > b.tag) return 1 * (state.sortBy === 'tag' ? dir : -1);
            return 0;
        });
        return rows;
    }

    function toggleTag(tag) {
        if (state.selectedSet[tag]) {
            delete state.selectedSet[tag];
            state.selected = state.selected.filter(function (t) { return t !== tag; });
        } else {
            state.selectedSet[tag] = true;
            state.selected.push(tag);
        }
        renderTable();
        renderSide();
    }

    function getFormattedSelection() {
        var list = state.selected.slice();
        if (state.sortSelected) list.sort();
        if (state.delim === 'space') return list.join(' ');
        if (state.delim === 'newline') return list.join('\n');
        return list.join(', ');
    }

    function getSectionByTag(tag) {
        for (var i = 0; i < state.sections.length; i++) {
            if (state.sections[i].tag === tag) return state.sections[i];
        }
        return null;
    }

    function openPreview(tag) {
        state.sideTab = 'preview';
        state.previewTag = tag;
        state.previewFilter = '';
        state.previewLines = [];
        state.previewError = '';
        state.previewTotal = 0;
        state.previewTruncated = false;
        state.previewLoading = true;
        renderSideTabs();
        renderSide();

        if (typeof o.onPreviewTag !== 'function') {
            state.previewLoading = false;
            state.previewError = tr('Rule preview is unavailable in this mode.');
            renderSide();
            return;
        }

        Promise.resolve()
            .then(function () { return o.onPreviewTag(state.listName, tag, 200); })
            .then(function (resp) {
                if (state.previewTag !== tag) return;
                var d = unwrapData(resp) || {};
                state.previewLines = Array.isArray(d.lines) ? d.lines : [];
                state.previewTotal = typeof d.total === 'number' ? d.total : state.previewLines.length;
                state.previewTruncated = !!d.truncated;
            })
            .catch(function (err) {
                if (state.previewTag !== tag) return;
                state.previewError = (err && err.message) || String(err);
            })
            .then(function () {
                if (state.previewTag !== tag) return;
                state.previewLoading = false;
                renderSide();
            });
    }

    // ─── Render summary & controls ─────────────────────────────

    function renderSummary() {
        summaryEl.innerHTML = '';
        if (!state.listName) {
            summaryEl.textContent = tr('Select a .dat list to inspect.');
            return;
        }
        if (state.loading) {
            summaryEl.textContent = tr('Indexing list...');
            return;
        }
        var parts = [];
        if (state.format) parts.push(tr('Format: ') + state.format);
        if (state.sourceSize > 0) parts.push(tr('File: ') + fmtBytes(state.sourceSize));
        parts.push(fmtNum(state.sections.length) + ' ' + tr('tags'));
        if (state.hasStats) parts.push(fmtNum(state.totalRules) + ' ' + tr('rules'));
        summaryEl.textContent = parts.join(' · ');
    }

    function updateSortButtons() {
        Object.keys(sortBtns).forEach(function (k) {
            var btn = sortBtns[k];
            var active = state.sortBy === k;
            var arrow = active ? (state.sortDir === 'asc' ? ' ↑' : ' ↓') : '';
            btn.textContent = btn._label + arrow;
            btn.className = 'gmg-inspect__sort-btn' + (active ? ' gmg-inspect__sort-btn--active' : '');
        });
    }

    function setSort(key) {
        if (state.sortBy === key) {
            state.sortDir = state.sortDir === 'asc' ? 'desc' : 'asc';
        } else {
            state.sortBy = key;
            state.sortDir = key === 'tag' ? 'asc' : 'desc';
        }
        state.visibleLimit = PAGE_STEP;
        updateSortButtons();
        renderTable();
    }

    function renderSideTabs() {
        selTabBtn.className = 'gmg-inspect-side__tab' + (state.sideTab === 'selection' ? ' gmg-inspect-side__tab--active' : '');
        selTabBtn.textContent = tr('Selected') + ' (' + state.selected.length + ')';
        prevTabBtn.className = 'gmg-inspect-side__tab' + (state.sideTab === 'preview' ? ' gmg-inspect-side__tab--active' : '');
        prevTabBtn.textContent = state.previewTag ? tr('Rules: ') + state.previewTag : tr('Rule preview');
    }

    // ─── Render tags table ─────────────────────────────────────

    function renderTable() {
        tbodyEl.innerHTML = '';
        footerEl.innerHTML = '';

        if (!state.listName) {
            countBadgeEl.textContent = '';
            tbodyEl.appendChild(h('tr', {}, [
                h('td', { 'colspan': '4', 'class': 'gmg-inspect__empty-cell' }, tr('Choose a .dat list above.')),
            ]));
            return;
        }
        if (state.loading) {
            countBadgeEl.textContent = '';
            tbodyEl.appendChild(h('tr', {}, [
                h('td', { 'colspan': '4', 'class': 'gmg-inspect__empty-cell' }, tr('Loading section index...')),
            ]));
            return;
        }

        var rows = getFilteredRows();
        countBadgeEl.textContent = rows.length + ' / ' + state.sections.length;

        if (rows.length === 0) {
            tbodyEl.appendChild(h('tr', {}, [
                h('td', { 'colspan': '4', 'class': 'gmg-inspect__empty-cell' },
                    state.onlySelected
                        ? tr('No selected tags match the filter.')
                        : tr('No tags match the search.')),
            ]));
            return;
        }

        var maxCount = 0;
        if (state.hasStats) {
            for (var m = 0; m < rows.length; m++) {
                if (rows[m].count !== null && rows[m].count > maxCount) {
                    maxCount = rows[m].count;
                }
            }
        }

        var shown = rows.slice(0, state.visibleLimit);
        shown.forEach(function (sec) {
            var isSel = !!state.selectedSet[sec.tag];
            var pct = maxCount > 0 && sec.count !== null ? Math.max(2, Math.round((sec.count / maxCount) * 100)) : 0;

            var previewBtn = h('button', {
                'type': 'button',
                'class': 'cbi-button gmg-btn gmg-btn--info gmg-inspect__preview-btn',
                'title': tr('Preview rules inside this tag'),
                'onclick': function (ev) {
                    ev.stopPropagation();
                    openPreview(sec.tag);
                },
            }, tr('Rules'));

            var countCell = sec.count === null
                ? h('td', { 'class': 'gmg-inspect__num gmg-inspect__muted' }, '—')
                : h('td', { 'class': 'gmg-inspect__num' }, [
                    h('div', { 'class': 'gmg-inspect__bar-wrap' }, [
                        h('span', { 'class': 'gmg-inspect__bar-track' }, [
                            h('span', { 'class': 'gmg-inspect__bar', 'style': 'width:' + pct + '%;' }),
                        ]),
                        h('span', { 'class': 'gmg-inspect__bar-val' }, fmtNum(sec.count)),
                    ]),
                ]);

            var trEl = h('tr', {
                'class': 'gmg-inspect__row' + (isSel ? ' gmg-inspect__row--selected' : ''),
                'onclick': function () { toggleTag(sec.tag); },
            }, [
                h('td', { 'class': 'gmg-inspect__tag-cell' }, [
                    h('div', { 'class': 'gmg-inspect__tag-inner' }, [
                        h('span', { 'class': 'gmg-inspect__mark' }, isSel ? '✓' : '+'),
                        h('span', { 'class': 'gmg-inspect__tag-name' }, sec.tag),
                    ]),
                ]),
                countCell,
                h('td', { 'class': 'gmg-inspect__num gmg-inspect__size' }, fmtBytes(sec.length)),
                h('td', { 'class': 'gmg-inspect__act' }, [previewBtn]),
            ]);
            tbodyEl.appendChild(trEl);
        });

        if (rows.length > shown.length) {
            var remaining = rows.length - shown.length;
            footerEl.appendChild(
                h('button', {
                    'type': 'button',
                    'class': 'cbi-button gmg-btn',
                    'onclick': function () {
                        state.visibleLimit += PAGE_STEP;
                        renderTable();
                    },
                }, tr('Show more (') + remaining + ')')
            );
            footerEl.appendChild(
                h('button', {
                    'type': 'button',
                    'class': 'cbi-button gmg-btn',
                    'onclick': function () {
                        state.visibleLimit = rows.length;
                        renderTable();
                    },
                }, tr('Show all (') + rows.length + ')')
            );
        }
    }

    // ─── Render right panel (Selection / Rule preview) ─────────

    function renderSide() {
        renderSideTabs();
        sideBodyEl.innerHTML = '';

        if (state.sideTab === 'preview') {
            if (!state.previewTag) {
                sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__empty' },
                    tr('Click "Rules" on any tag row to preview its entries.')));
                return;
            }
            if (state.previewLoading) {
                sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__empty' },
                    tr('Loading rules for ') + state.previewTag + '...'));
                return;
            }
            if (state.previewError) {
                sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__err' }, state.previewError));
                return;
            }

            var metaText = fmtNum(state.previewLines.length) + ' / ' + fmtNum(state.previewTotal) + ' ' + tr('rules');
            if (state.previewTruncated) metaText += ' (' + tr('preview truncated') + ')';

            var filterInput = h('input', {
                'type': 'text',
                'class': 'cbi-input-text gmg-field__input gmg-inspect__search',
                'placeholder': tr('Filter preview lines...'),
                'value': state.previewFilter,
            });
            var preEl = h('pre', { 'class': 'gmg-inspect-preview' });
            function paintLines() {
                var q = state.previewFilter.trim().toLowerCase();
                var list = q
                    ? state.previewLines.filter(function (ln) { return ln.toLowerCase().indexOf(q) >= 0; })
                    : state.previewLines;
                preEl.textContent = list.length > 0 ? list.join('\n') : tr('No matching rules in preview.');
            }
            filterInput.addEventListener('input', function () {
                state.previewFilter = filterInput.value;
                paintLines();
            });
            paintLines();

            var addPrevBtn = h('button', {
                'type': 'button',
                'class': 'cbi-button gmg-btn gmg-btn--ok gmg-inspect-side__mini',
                'onclick': function () {
                    toggleTag(state.previewTag);
                },
            }, state.selectedSet[state.previewTag] ? tr('Remove tag') : tr('+ Select tag'));

            var copyRulesBtn = h('button', {
                'type': 'button',
                'class': 'cbi-button gmg-btn gmg-inspect-side__mini',
                'onclick': function () {
                    copyText(preEl.textContent).then(function (ok) {
                        showStatus(ok ? tr('Preview rules copied.') : tr('Copy failed.'), ok ? 'ok' : 'err');
                    });
                },
            }, tr('Copy'));

            sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__meta' }, [
                h('span', {}, metaText),
                h('div', { 'class': 'gmg-inspect-side__meta-btns' }, [addPrevBtn, copyRulesBtn]),
            ]));
            sideBodyEl.appendChild(filterInput);
            sideBodyEl.appendChild(preEl);
            return;
        }

        // Selection builder tab
        if (state.selected.length === 0) {
            sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__empty' }, [
                h('div', {}, tr('No tags selected yet.')),
                h('div', { 'class': 'gmg-inspect-side__hint' },
                    tr('Click any row in the table to collect tags here for copy/paste.')),
            ]));
            return;
        }

        var selRules = 0;
        var hasSelStats = false;
        state.selected.forEach(function (tag) {
            var sec = getSectionByTag(tag);
            if (sec && sec.count !== null) {
                selRules += sec.count;
                hasSelStats = true;
            }
        });

        var statsLine = fmtNum(state.selected.length) + ' ' + tr('tags');
        if (hasSelStats) {
            statsLine += ' · ' + fmtNum(selRules) + ' ' + tr('rules');
            if (state.totalRules > 0) {
                statsLine += ' (' + ((selRules / state.totalRules) * 100).toFixed(1) + '%)';
            }
        }

        var chips = state.selected.map(function (tag) {
            return h('span', { 'class': 'gmg-inspect-chip' }, [
                h('span', {
                    'class': 'gmg-inspect-chip__name',
                    'title': tr('Preview rules'),
                    'onclick': function () { openPreview(tag); },
                }, tag),
                h('button', {
                    'type': 'button',
                    'class': 'gmg-inspect-chip__del',
                    'title': tr('Remove'),
                    'onclick': function () { toggleTag(tag); },
                }, '×'),
            ]);
        });

        var delimSelect = h('select', {
            'class': 'cbi-input-select gmg-field__input gmg-inspect-side__delim',
            'onchange': function () {
                state.delim = delimSelect.value;
                outTa.value = getFormattedSelection();
            },
        }, [
            { value: 'comma', label: tr('Comma (a, b)') },
            { value: 'space', label: tr('Space (a b)') },
            { value: 'newline', label: tr('Newline') },
        ].map(function (item) {
            var opt = h('option', { 'value': item.value }, item.label);
            if (item.value === state.delim) opt.selected = true;
            return opt;
        }));

        var sortSelChk = h('input', {
            'type': 'checkbox',
            'onchange': function () {
                state.sortSelected = !!sortSelChk.checked;
                outTa.value = getFormattedSelection();
            },
        });
        sortSelChk.checked = state.sortSelected;

        var outTa = h('textarea', {
            'class': 'gmg-field__textarea gmg-inspect-side__out',
            'readonly': 'readonly',
            'rows': '5',
        });
        outTa.value = getFormattedSelection();

        var copyBtn = h('button', {
            'type': 'button',
            'class': 'cbi-button gmg-btn gmg-btn--ok',
            'onclick': function () {
                copyText(outTa.value).then(function (ok) {
                    showStatus(
                        ok ? tr('Copied ') + state.selected.length + ' ' + tr('tags to clipboard.') : tr('Copy failed.'),
                        ok ? 'ok' : 'err'
                    );
                });
            },
        }, tr('Copy tags'));

        var clearBtn = h('button', {
            'type': 'button',
            'class': 'cbi-button gmg-btn gmg-btn--danger',
            'onclick': function () {
                state.selected = [];
                state.selectedSet = {};
                renderTable();
                renderSide();
            },
        }, tr('Clear'));

        sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__stats' }, statsLine));
        sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-chips' }, chips));
        sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__format' }, [
            delimSelect,
            h('label', { 'class': 'gmg-inspect-side__sort' }, [
                sortSelChk,
                h('span', {}, tr('Sort A–Z')),
            ]),
        ]));
        sideBodyEl.appendChild(outTa);
        sideBodyEl.appendChild(h('div', { 'class': 'gmg-inspect-side__actions' }, [
            copyBtn,
            clearBtn,
        ]));
    }

    // ─── Load list index ───────────────────────────────────────

    function loadList(name) {
        state.listName = name || '';
        state.sections = [];
        state.format = '';
        state.sourceSize = 0;
        state.totalRules = 0;
        state.hasStats = false;
        state.visibleLimit = PAGE_STEP;
        state.selected = [];
        state.selectedSet = {};
        state.previewTag = '';
        state.previewLines = [];
        state.previewError = '';
        state.sideTab = 'selection';
        showStatus('', 'ok');

        if (!state.listName) {
            state.loading = false;
            renderSummary();
            renderTable();
            renderSide();
            return;
        }

        state.loading = true;
        if (refreshBtn) refreshBtn.disabled = true;
        renderSummary();
        renderTable();
        renderSide();

        Promise.resolve()
            .then(function () { return o.onInspect(state.listName); })
            .then(function (resp) {
                if (state.listName !== name) return;
                var d = unwrapData(resp) || {};
                state.format = d.format || '';
                state.sourceSize = typeof d.source_size === 'number' ? d.source_size : 0;
                state.sections = normalizeSections(d);
                var total = 0;
                var hasStats = false;
                state.sections.forEach(function (sec) {
                    if (sec.count !== null) {
                        total += sec.count;
                        hasStats = true;
                    }
                });
                state.totalRules = total;
                state.hasStats = hasStats;
            })
            .catch(function (err) {
                if (state.listName !== name) return;
                showStatus((err && err.message) || String(err), 'err');
            })
            .then(function () {
                if (state.listName !== name) return;
                state.loading = false;
                if (refreshBtn) refreshBtn.disabled = false;
                renderSummary();
                renderTable();
                renderSide();
            });
    }

    // ─── Build layout ──────────────────────────────────────────

    var selectEl = h('select', {
        'class': 'cbi-input-select gmg-field__input gmg-inspect__list-select',
        'onchange': function () { loadList(selectEl.value); },
    });
    if (allLists.length === 0) {
        selectEl.appendChild(h('option', { 'value': '' }, tr('No lists configured')));
    } else {
        allLists.forEach(function (l) {
            var isDat = !l.output_type || l.output_type === 'dat';
            var label = l.name + (isDat ? '' : ' (' + l.output_type + ', not .dat)');
            var opt = h('option', { 'value': l.name }, label);
            if (!isDat) opt.disabled = true;
            selectEl.appendChild(opt);
        });
    }

    refreshBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn',
        'onclick': function () {
            if (state.listName && !state.loading) loadList(state.listName);
        },
    }, tr('Refresh'));

    var searchInput = h('input', {
        'type': 'text',
        'class': 'cbi-input-text gmg-field__input gmg-inspect__search',
        'placeholder': tr('Search tags...'),
    });
    searchInput.addEventListener('input', function () {
        state.search = searchInput.value;
        state.visibleLimit = PAGE_STEP;
        renderTable();
    });

    var clearSearchBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-inspect__clear-search',
        'title': tr('Clear search'),
        'onclick': function () {
            searchInput.value = '';
            state.search = '';
            state.visibleLimit = PAGE_STEP;
            renderTable();
        },
    }, '×');

    var addVisibleBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn gmg-btn--ok',
        'onclick': function () {
            var rows = getFilteredRows();
            if (rows.length === 0) return;
            rows.forEach(function (sec) {
                if (!state.selectedSet[sec.tag]) {
                    state.selectedSet[sec.tag] = true;
                    state.selected.push(sec.tag);
                }
            });
            renderTable();
            renderSide();
        },
    }, tr('+ Add visible'));

    onlySelBtn = h('button', {
        'type': 'button',
        'class': 'cbi-button gmg-btn',
        'onclick': function () {
            state.onlySelected = !state.onlySelected;
            state.visibleLimit = PAGE_STEP;
            onlySelBtn.className = 'cbi-button gmg-btn' + (state.onlySelected ? ' gmg-inspect__toggle--on' : '');
            onlySelBtn.textContent = state.onlySelected ? tr('Selected only') : tr('All tags');
            renderTable();
        },
    }, tr('All tags'));

    function makeSortBtn(key, label) {
        var b = h('button', {
            'type': 'button',
            'class': 'gmg-inspect__sort-btn',
            'onclick': function () { setSort(key); },
        }, label);
        b._label = label;
        sortBtns[key] = b;
        return b;
    }

    var tableEl = h('table', { 'class': 'gmg-inspect__table' }, [
        h('thead', {}, [
            h('tr', {}, [
                h('th', { 'class': 'gmg-inspect__th-tag' }, [makeSortBtn('tag', tr('Tag'))]),
                h('th', { 'class': 'gmg-inspect__th-num' }, [makeSortBtn('count', tr('Rules'))]),
                h('th', { 'class': 'gmg-inspect__th-num' }, [makeSortBtn('length', tr('Size'))]),
                h('th', { 'class': 'gmg-inspect__th-act' }, tr('Inspect')),
            ]),
        ]),
        tbodyEl,
    ]);
    tableWrapEl.appendChild(tableEl);

    selTabBtn = h('button', {
        'type': 'button',
        'class': 'gmg-inspect-side__tab gmg-inspect-side__tab--active',
        'onclick': function () {
            state.sideTab = 'selection';
            renderSide();
        },
    }, tr('Selected (0)'));

    prevTabBtn = h('button', {
        'type': 'button',
        'class': 'gmg-inspect-side__tab',
        'onclick': function () {
            state.sideTab = 'preview';
            renderSide();
        },
    }, tr('Rule preview'));

    var workspace = h('div', { 'class': 'gmg-inspect__layout' }, [
        h('section', { 'class': 'gmg-section gmg-inspect__main' }, [
            h('div', { 'class': 'gmg-section__head gmg-section__head--row' }, [
                h('span', { 'class': 'gmg-section__title' }, tr('Tags')),
                countBadgeEl,
            ]),
            h('div', { 'class': 'gmg-inspect__toolbar' }, [
                h('div', { 'class': 'gmg-inspect__search-wrap' }, [
                    searchInput,
                    clearSearchBtn,
                ]),
                onlySelBtn,
                addVisibleBtn,
            ]),
            tableWrapEl,
            footerEl,
        ]),
        h('aside', { 'class': 'gmg-section gmg-inspect-side' }, [
            h('div', { 'class': 'gmg-inspect-side__tabs' }, [
                selTabBtn,
                prevTabBtn,
            ]),
            sideBodyEl,
        ]),
    ]);

    var root = h('div', { 'class': 'gmg-page gmg-inspect' }, [
        h('div', { 'class': 'gmg-page__head' }, [
            h('h2', { 'class': 'gmg-page__title' }, tr('Inspect')),
            summaryEl,
        ]),
        statusEl,
        h('div', { 'class': 'gmg-inspect__picker' }, [
            h('label', { 'class': 'gmg-field__label gmg-inspect__picker-label' }, tr('Compiled .dat list')),
            selectEl,
            refreshBtn,
        ]),
        workspace,
    ]);

    updateSortButtons();

    var initial = '';
    if (o.initialList && datLists.some(function (l) { return l.name === o.initialList; })) {
        initial = o.initialList;
    } else if (datLists.length > 0) {
        initial = datLists[0].name;
    }
    if (initial) {
        selectEl.value = initial;
        loadList(initial);
    } else {
        renderSummary();
        renderTable();
        renderSide();
    }

    return root;
}
