'use strict';
'require baseclass';
'require uci';
'require getmygeo.api as api';
'require getmygeo.modal as modal';

// Прикладное описание формы списка.
//
// Поля сгруппированы в три визуальные секции. Group, timezone
// и at в форме нет:
//
//   - group редактируется в Edit groups (drag-and-drop);
//   - timezone глобальная, в конфиге демона;
//   - at — расписание по конкретному часу — не нужно.
//
// Универсальный движок формы — в modal.js. Здесь только
// описание полей, валидация и обработчик сохранения.
//
// Колбэк opts.onChanged зовётся при успешном сохранении.
// Имя отражает суть: на сервере данные изменились, вызывающий
// (главная страница, groups-модалка) должен это увидеть.
// Никаких «onSaved после закрытия» — колбэк зовётся в момент
// успеха RPC, до ui.hideModal().

var V = api.validators;

function readRoots(outputType) {
    var key = outputType === 'srs' ? 'path_configs_dir' : 'path_output_dir';
    var raw = uci.get('getmygeo', 'limits', key);
    if (!raw && typeof uci.sections === 'function') {
        var secs = uci.sections('getmygeo', 'sandbox') || [];
        if (secs.length > 0) {
            raw = secs[0][key];
        }
    }
    return String(raw || '')
        .split(',')
        .map(function (s) { return s.trim(); })
        .filter(Boolean);
}

function buildSections(src) {
    return [
        {
            fields: [
                {
                    name: 'name',
                    label: _('Name'),
                    kind: 'text',
                    value: src.name,
                    placeholder: 'discord',
                    readonly: !!src.name,
                },
                {
                    name: 'enabled',
                    label: _('Enabled'),
                    kind: 'toggle',
                    value: src.enabled,
                },
                {
                    name: 'type',
                    label: _('Type'),
                    kind: 'select',
                    value: src.type,
                    options: [
                        { value: 'ip', label: _('IP (GeoIP)') },
                        { value: 'domain', label: _('Domain (Geosite)') },
                    ],
                    span: 2,
                },
            ],
        },
        {
            fields: [
                {
                    name: 'url',
                    label: _('URL'),
                    kind: 'text',
                    value: src.url,
                    placeholder: 'https://example.com/list.lst',
                    span: 2,
                },
                {
                    name: 'path',
                    label: _('Custom path'),
                    kind: 'text',
                    value: src.path,
                    placeholder: _('Empty for default'),
                    span: 2,
                },
                {
                    name: 'output_type',
                    label: _('Output format'),
                    kind: 'select',
                    value: src.output_type || 'dat',
                    options: [
                        { value: 'dat', label: 'V2Ray .dat' },
                        { value: 'plain', label: _('Plain text') },
                        { value: 'srs', label: 'Sing-Box .srs' },
                        { value: 'mrs', label: 'Mihomo .mrs' },
                        { value: 'json', label: 'Sing-Box .json' },
                        { value: 'dnsmasq', label: 'dnsmasq' },
                        { value: 'nftables', label: 'nftables' },
                        { value: 'adblock', label: 'AdBlock' },
                        { value: 'mihomo', label: 'Mihomo text' },
                    ],
                    span: 2,
                },
            ],
        },
        {
            fields: [
                {
                    name: 'interval',
                    label: _('Interval (min)'),
                    kind: 'text',
                    value: src.interval > 0 ? src.interval : '',
                    placeholder: _('Empty for global default'),
                },
                {
                    name: 'tag',
                    label: _('Tag inside .dat'),
                    kind: 'text',
                    value: src.tag,
                    placeholder: _('Empty — use name'),
                },
            ],
        },
    ];
}

function open(listOrNull, options) {
    var isEdit = !!listOrNull;
    var opts = options || {};

    var src = listOrNull || {
        name: '',
        url: '',
        type: 'ip',
        enabled: true,
        output_type: 'dat',
        path: '',
        tag: '',
        interval: '',
        group: opts.defaultGroup || '',
    };

    // group не в форме, но нужен в payload. При edit — текущий,
    // при create — defaultGroup из контекста.
    var groupValue = src.group || opts.defaultGroup || null;

    var sections = buildSections(src);

    return modal.open({
        title: isEdit ? _('Edit list') : _('New list'),
        sections: sections,
        saveLabel: isEdit ? _('Save') : _('Create'),

        validate: function (values) {
            var roots = readRoots(values.output_type);
            return V.validateList(values, roots);
        },

        onSave: function (values) {
            var intervalRaw = values.interval;
            var payload = {
                name: values.name,
                enabled: !!values.enabled,
                type: values.type,
                url: values.url,
                path: values.path || '',
                tag: values.tag || '',
                interval: intervalRaw === null || intervalRaw === undefined || intervalRaw === ''
                    ? 0
                    : Number(intervalRaw),
                output_type: values.output_type,
                timezone: src.timezone || '',
                at: src.at || '',
                group: groupValue || '',
            };
            var tag = isEdit ? 'list.set' : 'list.create';
            return api.call(tag, payload).then(function (resp) {
                if (!resp || resp.ok !== true) {
                    throw new Error((resp && resp.error) || 'request rejected');
                }
                return resp.data;
            });
        },

        afterSave: function (data) {
            if (typeof opts.onChanged === 'function') {
                opts.onChanged(data && data.list);
            }
        },

        onCancel: opts.onCancel,
    });
}

return baseclass.extend({
    open: open,
});