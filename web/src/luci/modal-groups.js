'use strict';
'require baseclass';
'require ui';
'require getmygeo.api as api';

// Редактор структуры: группы и их содержимое.
//
// draft:
//   groups:    [{ original, name, deleted, members: [listName] }]
//   ungrouped: { members: [listName] } — синтетическая группа,
//              без original, без имени, без кнопок Del и переименования
//   listsByName: { name: {info, originalGroup} }
//
// Операции на Save, в порядке применения:
//
//   group.create {name}          — для original === null
//   group.set   {name, new_name} — переименование
//   list.set    {name, group}    — перемещение между группами
//   group.delete {name}          — удаление группы
//
// Порядок: сначала удаляем группы, потом переименовываем
// (с временным именем для циклов/конфликтов), потом создаём
// новые, потом двигаем списки. Реализация — api.planGroupOps.
//
// Модалка не хранит «сессию с накопленными изменениями».
// Каждый успешный RPC немедленно оповещает вызывающего через
// onChanged — включая успех суб-модалки Add DB. Если после
// этого пользователь закроет модалку кнопкой Cancel, главная
// страница уже знает, что данные на сервере изменились, и
// обновится. Никаких флагов «были ли изменения» не нужно.

function buildDraft(lists, groups) {
    var listsByName = {};
    lists.forEach(function (l) {
        listsByName[l.name] = {
            info: l,
            originalGroup: l.group || '',
        };
    });

    var draftGroups = groups.map(function (g) {
        return {
            original: g.name,
            name: g.name,
            deleted: false,
            members: [],
        };
    });

    var ungrouped = {
        isUngrouped: true,
        members: [],
    };

    var groupByName = {};
    draftGroups.forEach(function (g) { groupByName[g.name] = g; });

    lists.forEach(function (l) {
        var g = l.group || '';
        if (g && groupByName[g]) {
            groupByName[g].members.push(l.name);
        } else {
            ungrouped.members.push(l.name);
        }
    });

    return {
        groups: draftGroups,
        ungrouped: ungrouped,
        listsByName: listsByName,
    };
}

function validateDraft(draft) {
    var seen = Object.create(null);
    for (var i = 0; i < draft.groups.length; i++) {
        var g = draft.groups[i];
        if (g.deleted) continue;
        if (!g.name) return _('empty group name');
        if (!/^[a-zA-Z0-9_-]{1,64}$/.test(g.name)) {
            return _('invalid group name: ') + g.name;
        }
        if (seen[g.name]) return _('duplicate group: ') + g.name;
        seen[g.name] = true;
    }
    return null;
}

function buildOps(draft) {
    return api.planGroupOps(draft);
}

function open(lists, groups, options) {
    var draft = buildDraft(lists, groups);
    openWithDraft(draft, options);
}

function openWithDraft(draft, options) {
    var opts = options || {};

    var root = E('div', { 'class': 'gmg-groups-modal' });
    var bubblesEl = E('div', { 'class': 'gmg-groups-modal__bubbles' });

    var errBox = E('div', {
        'class': 'gmg-modal__error',
        'style': 'display:none;',
    });

    function showError(msg) {
        errBox.style.display = 'block';
        errBox.textContent = msg;
    }
    function clearError() {
        errBox.style.display = 'none';
        errBox.textContent = '';
    }

    function notifyChanged() {
        if (typeof opts.onChanged === 'function') opts.onChanged();
    }

    function findGroupOf(listName) {
        for (var i = 0; i < draft.groups.length; i++) {
            if (draft.groups[i].deleted) continue;
            if (draft.groups[i].members.indexOf(listName) >= 0) {
                return draft.groups[i];
            }
        }
        if (draft.ungrouped.members.indexOf(listName) >= 0) {
            return draft.ungrouped;
        }
        return null;
    }

    function moveList(listName, toGroup) {
        var from = findGroupOf(listName);
        if (!from || from === toGroup) return;
        var i = from.members.indexOf(listName);
        if (i >= 0) from.members.splice(i, 1);
        toGroup.members.push(listName);
    }

    function renderCard(listName) {
        var card = E('div', {
            'class': 'gmg-list-card',
            'draggable': 'true',
            'data-list-name': listName,
        }, listName);

        card.addEventListener('dragstart', function (e) {
            e.dataTransfer.setData('text/plain', listName);
            e.dataTransfer.effectAllowed = 'move';
            card.classList.add('gmg-list-card--dragging');
        });
        card.addEventListener('dragend', function () {
            card.classList.remove('gmg-list-card--dragging');
        });
        return card;
    }

    function renderBubble(group) {
        var isUngrouped = !!group.isUngrouped;

        var nameEl;
        if (isUngrouped) {
            nameEl = E('div', {
                'class': 'gmg-group-bubble__name-static',
            }, _('Ungrouped'));
        } else {
            var input = E('input', {
                'type': 'text',
                'class': 'cbi-input-text gmg-group-bubble__name-input',
                'value': group.name,
                'placeholder': _('group name'),
            });
            input.addEventListener('input', function () {
                group.name = input.value.trim();
            });
            nameEl = input;
        }

        var delBtn;
        if (isUngrouped) {
            delBtn = E('span');
        } else {
            delBtn = E('button', {
                'class': 'cbi-button gmg-btn gmg-btn--danger gmg-group-bubble__del',
                'type': 'button',
            }, _('Del'));
            delBtn.addEventListener('click', function () {
                if (group.members.length > 0) {
                    group.members.forEach(function (m) {
                        if (draft.ungrouped.members.indexOf(m) < 0) {
                            draft.ungrouped.members.push(m);
                        }
                    });
                    group.members = [];
                }
                if (group.original === null) {
                    var i = draft.groups.indexOf(group);
                    if (i >= 0) draft.groups.splice(i, 1);
                } else {
                    group.deleted = true;
                }
                renderAll();
            });
        }

        var head = E('div', { 'class': 'gmg-group-bubble__head' }, [
            nameEl,
            delBtn,
        ]);

        var cardsEl = E('div', { 'class': 'gmg-group-bubble__cards' });
        group.members.forEach(function (n) {
            cardsEl.appendChild(renderCard(n));
        });
        if (group.members.length === 0) {
            cardsEl.appendChild(E('div', {
                'class': 'gmg-group-bubble__empty',
            }, _('Empty')));
        }

        var isUnsavedGroup = !isUngrouped && group.original === null;
        var addBtnAttrs = {
            'class': 'cbi-button cbi-button-neutral gmg-btn gmg-btn--ok gmg-group-bubble__add',
            'type': 'button',
        };
        if (isUnsavedGroup) {
            addBtnAttrs.disabled = true;
            addBtnAttrs.title = _('Save the new group before adding lists to it');
        }
        var addBtn = E('button', addBtnAttrs, '+ ' + _('Add DB'));

        if (!isUnsavedGroup) {
            addBtn.addEventListener('click', function () {
                // On the server, an existing renamed group still has
                // name group.original until Save commits the rename.
                var targetGroup = isUngrouped ? '' : group.original;
                L.require('getmygeo.modal-list').then(function (m) {
                    m.open(null, {
                        defaultGroup: targetGroup,
                        onChanged: function (list) {
                            if (list && list.name) {
                                draft.listsByName[list.name] = {
                                    info: list,
                                    originalGroup: targetGroup,
                                };
                                group.members.push(list.name);
                            }
                            // Отмечаем, что на сервере уже есть изменения,
                            // но не перезагружаем страницу, пока открыта
                            // модалка групп — иначе потеряется черновик.
                            dirtyFromChild = true;
                            openWithDraft(draft, Object.assign({}, opts, {
                                _dirty: true,
                            }));
                        },
                        onCancel: function () {
                            openWithDraft(draft, Object.assign({}, opts, {
                                _dirty: dirtyFromChild,
                            }));
                        },
                    });
                }).catch(function (e) {
                    showError(String((e && e.message) || e));
                });
            });
        }

        var body = E('div', { 'class': 'gmg-group-bubble__body' }, [
            cardsEl,
            addBtn,
        ]);

        var bubble = E('div', {
            'class': 'gmg-group-bubble' +
                (isUngrouped ? ' gmg-group-bubble--ungrouped' : ''),
        }, [head, body]);

        bubble.addEventListener('dragover', function (e) {
            e.preventDefault();
            e.dataTransfer.dropEffect = 'move';
            bubble.classList.add('gmg-group-bubble--drop-target');
        });
        bubble.addEventListener('dragleave', function (e) {
            if (bubble.contains(e.relatedTarget)) return;
            bubble.classList.remove('gmg-group-bubble--drop-target');
        });
        bubble.addEventListener('drop', function (e) {
            e.preventDefault();
            bubble.classList.remove('gmg-group-bubble--drop-target');
            var listName = e.dataTransfer.getData('text/plain');
            if (!listName) return;
            moveList(listName, group);
            renderAll();
        });

        return bubble;
    }

    var btnAddGroup = E('button', {
        'class': 'cbi-button cbi-button-neutral gmg-btn gmg-btn--ok',
        'type': 'button',
    }, '+ ' + _('Add group'));

    btnAddGroup.addEventListener('click', function () {
        draft.groups.push({
            original: null,
            name: '',
            deleted: false,
            members: [],
        });
        renderAll();
        var inputs = root.querySelectorAll('.gmg-group-bubble__name-input');
        if (inputs.length) inputs[inputs.length - 1].focus();
    });

    function renderAll() {
        root.innerHTML = '';
        root.appendChild(errBox);
        root.appendChild(E('div', {
            'class': 'gmg-groups-modal__toolbar',
        }, [btnAddGroup]));

        bubblesEl.innerHTML = '';
        draft.groups.forEach(function (g) {
            if (g.deleted) return;
            bubblesEl.appendChild(renderBubble(g));
        });
        bubblesEl.appendChild(renderBubble(draft.ungrouped));
        root.appendChild(bubblesEl);
    }

    var btnSave = E('button', {
        'class': 'cbi-button cbi-button-apply gmg-btn gmg-btn--ok',
        'style': 'margin-left:10px;',
    }, _('Save'));

    var btnCancel = E('button', {
        'class': 'cbi-button cbi-button-neutral gmg-btn gmg-btn--warn',
    }, _('Cancel'));

    var dirtyFromChild = !!opts._dirty;

    btnCancel.addEventListener('click', function () {
        ui.hideModal();
        if (dirtyFromChild) notifyChanged();
    });

    btnSave.addEventListener('click', function () {
        clearError();

        var err = validateDraft(draft);
        if (err) { showError(err); return; }

        var ops = buildOps(draft);
        if (ops.length === 0) {
            ui.hideModal();
            if (dirtyFromChild) notifyChanged();
            return;
        }

        btnSave.disabled = true;
        btnSave.textContent = _('Saving...');

        var chain = Promise.resolve();
        ops.forEach(function (op) {
            chain = chain.then(function () {
                return api.call(op.tag, op.payload).then(function (resp) {
                    if (!resp || resp.ok !== true) {
                        throw new Error((resp && resp.error) || 'rejected');
                    }
                    return resp;
                });
            });
        });

        chain.then(function () {
            ui.hideModal();
            notifyChanged();
        }).catch(function (e) {
            btnSave.disabled = false;
            btnSave.textContent = _('Save');
            showError(String((e && e.message) || e));
        });
    });

    renderAll();

    ui.showModal(_('Edit groups'), [
        root,
        E('div', {
            'class': 'right',
            'style': 'margin-top:15px;display:flex;justify-content:flex-end;',
        }, [btnCancel, btnSave]),
    ]);
}

return baseclass.extend({
    open: open,
});