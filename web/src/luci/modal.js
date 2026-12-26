'use strict';
'require baseclass';
'require ui';

// Универсальная LuCI-модалка с формой.
//
// opts:
//   title       — заголовок
//   sections    — [{label, fields: [...]}, ...]
//                 либо плоский fields: [...] — оборачивается
//                 в одну безымянную секцию
//   validate    — function(values) → {valid, errors}
//   onSave      — function(values) → Promise
//   afterSave   — function(resp) — опционально
//   saveLabel   — строка — опционально
//
// Поле (spec):
//   name        — ключ в values
//   label       — видимый лейбл
//   kind        — 'text' | 'textarea' | 'select' | 'toggle' | 'flag'
//   value       — начальное значение
//   placeholder — для text
//   readonly    — для text
//   options     — [{value, label}] для select
//   span        — 2 — растянуть на всю ширину сетки
//   help        — подпись под полем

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
        // input — невидимый checkbox, label — видимый
        // переключатель. Read/Write работают с input.checked.
        //
        // Обёртка gmg-toggle-wrap имеет ту же высоту, что и
        // .gmg-field__input (34px), и центрирует сам toggle
        // по вертикали. Без неё toggle прижат к верху строки
        // и визуально «плавает» относительно текстовых полей.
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

    return { el: el, input: input, errorEl: errorEl, spec: f };
}

function readValue(field) {
    var f = field.spec;
    if (f.kind === 'flag' || f.kind === 'toggle') return field.input.checked;
    var v = field.input.value;
    if (typeof v === 'string') v = v.trim();
    // Пустая строка → null — единообразно: «не задано» для
    // опциональных полей.
    return v === '' ? null : v;
}

function open(opts) {
    // Обратная совместимость: если задан opts.fields, а не
    // opts.sections — оборачиваем в одну секцию без заголовка.
    var sections = opts.sections;
    if (!sections) {
        sections = [{ fields: opts.fields || [] }];
    }

    // allFieldNodes — плоский список для поиска и сбора.
    // sectionEls — иерархия для рендера.
    var allFieldNodes = [];
    var sectionEls = sections.map(function (sec) {
        var fieldNodes = sec.fields.map(fieldEl);
        var grid = E('div', { 'class': 'gmg-modal__grid' },
            fieldNodes.map(function (fn) { return fn.el; }));

        var sectionEl;
        if (sec.collapsible) {
            var detailsAttrs = { 'class': 'gmg-modal__details' };
            if (!sec.collapsed) detailsAttrs.open = '';
            sectionEl = E('details', detailsAttrs, [
                E('summary', {
                    'class': 'gmg-modal__section-title gmg-modal__section-toggle',
                }, sec.label || _('Advanced')),
                grid,
            ]);
            fieldNodes.forEach(function (fn) { fn.detailsEl = sectionEl; });
            allFieldNodes = allFieldNodes.concat(fieldNodes);
            return E('div', { 'class': 'gmg-modal__section' }, [sectionEl]);
        }

        allFieldNodes = allFieldNodes.concat(fieldNodes);
        var sectionChildren = [];
        if (sec.label) {
            sectionChildren.push(E('div', {
                'class': 'gmg-modal__section-title',
            }, sec.label));
        }
        sectionChildren.push(grid);

        return E('div', { 'class': 'gmg-modal__section' }, sectionChildren);
    });

    var errBox = E('div', {
        'class': 'gmg-modal__error',
        'style': 'display:none;',
    });

    function clearErrors() {
        allFieldNodes.forEach(function (fn) {
            fn.errorEl.textContent = '';
        });
        errBox.style.display = 'none';
        errBox.textContent = '';
    }

    function showFieldErrors(errors) {
        Object.keys(errors).forEach(function (k) {
            var fn = allFieldNodes.find(function (x) {
                return x.spec.name === k;
            });
            if (fn) {
                fn.errorEl.textContent = errors[k];
                if (fn.detailsEl) fn.detailsEl.open = true;
            }
        });
    }

    function showBackendError(msg) {
        errBox.style.display = 'block';
        errBox.textContent = msg;
    }

    function collect() {
        var out = {};
        allFieldNodes.forEach(function (fn) {
            out[fn.spec.name] = readValue(fn);
        });
        return out;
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