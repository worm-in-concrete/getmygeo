'use strict';
'require baseclass';
'require ui';

// Универсальная LuCI-модалка с формой.
//
// opts:
//   title         — заголовок
//   sections      — [{label, collapsible, collapsed, fields: [...], groups: [{label, fields}]}]
//                   либо плоский fields: [...] — оборачивается в одну безымянную секцию
//   validate      — function(values) → {valid, errors}
//   onFieldChange — function(ctx) — вызывается при изменении поля
//   onSave        — function(values) → Promise
//   afterSave     — function(resp) — опционально
//   saveLabel     — строка — опционально
//
// Поле (spec):
//   name        — ключ в values
//   label       — видимый лейбл
//   kind        — 'text' | 'textarea' | 'select' | 'toggle' | 'flag'
//   value       — начальное значение
//   placeholder — для text / textarea
//   readonly    — для text / textarea
//   rows        — для textarea
//   options     — [{value, label}] для select
//   span        — 2 — растянуть на всю ширину сетки
//   help        — подпись под полем
//   showWhen    — function(values) → boolean (динамическая видимость)

function fieldEl(f) {
    var input;
    var inputForDisplay;

    if (f.kind === 'select') {
        input = E('select', {
            'class': 'cbi-input-select gmg-field__input',
        });
        var matched = false;
        (f.options || []).forEach(function (o) {
            var opt = E('option', { 'value': o.value }, o.label);
            if (String(o.value) === String(f.value)) {
                opt.selected = true;
                matched = true;
            }
            input.appendChild(opt);
        });
        if (!matched && f.value !== undefined && f.value !== null && f.value !== '') {
            var extraOpt = E('option', { 'value': String(f.value) }, String(f.value));
            extraOpt.selected = true;
            input.appendChild(extraOpt);
        }
        inputForDisplay = input;

    } else if (f.kind === 'toggle') {
        input = E('input', { 'type': 'checkbox' });
        if (f.value) input.checked = true;
        inputForDisplay = E('div', { 'class': 'gmg-toggle-wrap' }, [
            E('label', { 'class': 'gmg-toggle' }, [
                input,
                E('span', { 'class': 'gmg-toggle__slider' }),
            ]),
        ]);

    } else if (f.kind === 'flag') {
        input = E('input', {
            'type': 'checkbox',
            'class': 'cbi-checkbox gmg-field__input',
        });
        if (f.value) input.checked = true;
        inputForDisplay = input;

    } else if (f.kind === 'textarea') {
        input = E('textarea', {
            'class': 'cbi-input-textarea gmg-field__textarea',
            'rows': String(f.rows || 3),
            'placeholder': f.placeholder || '',
        }, f.value === undefined || f.value === null ? '' : String(f.value));
        if (f.readonly) input.readOnly = true;
        inputForDisplay = input;

    } else {
        input = E('input', {
            'type': 'text',
            'class': 'cbi-input-text gmg-field__input',
            'value': f.value === undefined || f.value === null
                ? '' : String(f.value),
            'placeholder': f.placeholder || '',
        });
        if (f.readonly) input.readOnly = true;
        inputForDisplay = input;
    }

    var errorEl = E('div', { 'class': 'gmg-field__error' });

    var children = [
        E('label', { 'class': 'gmg-field__label' }, f.label),
        inputForDisplay,
    ];
    if (f.help) {
        children.push(E('div', { 'class': 'gmg-field__help' }, f.help));
    }
    children.push(errorEl);

    var el = E('div', {
        'class': 'gmg-field'
            + (f.span === 2 ? ' gmg-field--full' : ''),
    }, children);

    return { el: el, input: input, errorEl: errorEl, spec: f, hidden: false };
}

function readValue(field) {
    var f = field.spec;
    if (f.kind === 'flag' || f.kind === 'toggle') return field.input.checked;
    var v = field.input.value;
    if (typeof v === 'string') v = v.trim();
    return v === '' ? null : v;
}

function open(opts) {
    var sections = opts.sections;
    if (!sections) {
        sections = [{ fields: opts.fields || [] }];
    }

    var allFieldNodes = [];
    var sectionEls = sections.map(function (sec) {
        var secFieldNodes = [];
        var bodyChildren = [];

        if (Array.isArray(sec.groups) && sec.groups.length > 0) {
            sec.groups.forEach(function (grp, gIdx) {
                var groupNodes = (grp.fields || []).map(fieldEl);
                secFieldNodes = secFieldNodes.concat(groupNodes);

                var groupChildren = [];
                if (gIdx > 0) {
                    groupChildren.push(E('div', { 'class': 'gmg-modal__divider' }));
                }
                if (grp.label) {
                    groupChildren.push(E('div', { 'class': 'gmg-modal__group-title' }, grp.label));
                }
                groupChildren.push(E('div', { 'class': 'gmg-modal__grid' },
                    groupNodes.map(function (fn) { return fn.el; })));
                bodyChildren.push(E('div', { 'class': 'gmg-modal__group' }, groupChildren));
            });
        } else {
            var fieldNodes = (sec.fields || []).map(fieldEl);
            secFieldNodes = secFieldNodes.concat(fieldNodes);
            bodyChildren.push(E('div', { 'class': 'gmg-modal__grid' },
                fieldNodes.map(function (fn) { return fn.el; })));
        }

        if (sec.collapsible) {
            var detailsAttrs = { 'class': 'gmg-modal__details' };
            if (!sec.collapsed) detailsAttrs.open = '';
            var detailsEl = E('details', detailsAttrs, [
                E('summary', {
                    'class': 'gmg-modal__section-title gmg-modal__section-toggle',
                }, sec.label || _('Advanced')),
                E('div', { 'class': 'gmg-modal__details-body' }, bodyChildren),
            ]);
            secFieldNodes.forEach(function (fn) { fn.detailsEl = detailsEl; });
            allFieldNodes = allFieldNodes.concat(secFieldNodes);
            return E('div', { 'class': 'gmg-modal__section' }, [detailsEl]);
        }

        allFieldNodes = allFieldNodes.concat(secFieldNodes);
        var sectionChildren = [];
        if (sec.label) {
            sectionChildren.push(E('div', {
                'class': 'gmg-modal__section-title',
            }, sec.label));
        }
        sectionChildren = sectionChildren.concat(bodyChildren);

        return E('div', { 'class': 'gmg-modal__section' }, sectionChildren);
    });

    var errBox = E('div', {
        'class': 'gmg-modal__error',
        'style': 'display:none;',
    });

    function findField(name) {
        return allFieldNodes.find(function (x) { return x.spec.name === name; }) || null;
    }

    function collect() {
        var out = {};
        allFieldNodes.forEach(function (fn) {
            out[fn.spec.name] = readValue(fn);
        });
        return out;
    }

    function syncVisibility() {
        var values = collect();
        allFieldNodes.forEach(function (fn) {
            if (typeof fn.spec.showWhen !== 'function') return;
            var visible = !!fn.spec.showWhen(values);
            fn.hidden = !visible;
            fn.el.classList.toggle('gmg-field--hidden', !visible);
        });
    }

    var helperCtx = {
        setValue: function (name, val) {
            var fn = findField(name);
            if (!fn) return;
            if (fn.spec.kind === 'flag' || fn.spec.kind === 'toggle') {
                fn.input.checked = !!val;
            } else {
                fn.input.value = val === undefined || val === null ? '' : String(val);
            }
        },
        setPlaceholder: function (name, ph) {
            var fn = findField(name);
            if (!fn) return;
            if (fn.input && 'placeholder' in fn.input) {
                fn.input.placeholder = ph === undefined || ph === null ? '' : String(ph);
            }
        },
        getValue: function (name) {
            var fn = findField(name);
            return fn ? readValue(fn) : null;
        },
    };

    allFieldNodes.forEach(function (fn) {
        var handler = function () {
            if (typeof opts.onFieldChange === 'function') {
                opts.onFieldChange(Object.assign({
                    name: fn.spec.name,
                    value: readValue(fn),
                    values: collect(),
                }, helperCtx));
            }
            syncVisibility();
        };
        fn.input.addEventListener('change', handler);
        if (fn.spec.liveChange) {
            fn.input.addEventListener('input', handler);
        }
    });
    syncVisibility();

    function clearErrors() {
        allFieldNodes.forEach(function (fn) {
            fn.errorEl.textContent = '';
        });
        errBox.style.display = 'none';
        errBox.textContent = '';
    }

    function showFieldErrors(errors) {
        Object.keys(errors).forEach(function (k) {
            var fn = findField(k);
            if (fn && !fn.hidden) {
                fn.errorEl.textContent = errors[k];
                if (fn.detailsEl) fn.detailsEl.open = true;
            }
        });
    }

    function showBackendError(msg) {
        errBox.style.display = 'block';
        errBox.textContent = msg;
    }

    var btnSave = E('button', {
        'class': 'cbi-button cbi-button-apply gmg-btn gmg-btn--ok',
        'style': 'margin-left:10px;',
    }, opts.saveLabel || _('Save'));

    var btnCancel = E('button', {
        'class': 'cbi-button cbi-button-neutral gmg-btn gmg-btn--warn',
    }, _('Cancel'));

    btnCancel.addEventListener('click', function () {
        ui.hideModal();
        if (typeof opts.onCancel === 'function') opts.onCancel();
    });

    btnSave.addEventListener('click', function () {
        clearErrors();
        var values = collect();

        var result = opts.validate ? opts.validate(values) : { valid: true };
        if (!result.valid) {
            showFieldErrors(result.errors || {});
            return;
        }

        btnSave.disabled = true;
        var label = btnSave.textContent;
        btnSave.textContent = _('Saving...');

        Promise.resolve(opts.onSave(values)).then(function (resp) {
            ui.hideModal();
            if (opts.afterSave) opts.afterSave(resp);
        }).catch(function (err) {
            btnSave.disabled = false;
            btnSave.textContent = label;
            showBackendError(String((err && err.message) || err));
        });
    });

    var content = E('div', { 'class': 'gmg-modal__body' },
        [errBox].concat(sectionEls));

    ui.showModal(opts.title, [
        content,
        E('div', {
            'class': 'right',
            'style': 'margin-top:15px;display:flex;justify-content:flex-end;',
        }, [btnCancel, btnSave]),
    ]);
}

return baseclass.extend({
    open: open,
});
