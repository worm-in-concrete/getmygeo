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

function hasAdvancedValues(src) {
    return !!(
        src.proxy ||
        src.user_agent ||
        (Array.isArray(src.headers) && src.headers.length > 0) ||
        (Array.isArray(src.sources) && src.sources.length > 0) ||
        src.select_tag ||
        (Array.isArray(src.attr_filter) && src.attr_filter.length > 0) ||
        (Array.isArray(src.include) && src.include.length > 0) ||
        (Array.isArray(src.exclude) && src.exclude.length > 0) ||
        src.aggregate ||
        src.split_mode ||
        src.format_version > 0 ||
        src.format_target
    );
}

function joinLines(arr) {
    return Array.isArray(arr) ? arr.join('\n') : '';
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
        {
            label: _('Advanced options'),
            collapsible: true,
            collapsed: !hasAdvancedValues(src),
            fields: [
                {
                    name: 'proxy',
                    label: _('Proxy URL'),
                    kind: 'text',
                    value: src.proxy || '',
                    placeholder: 'socks5h://127.0.0.1:1080',
                },
                {
                    name: 'user_agent',
                    label: _('User-Agent'),
                    kind: 'text',
                    value: src.user_agent || '',
                    placeholder: _('Empty for global default'),
                },
                {
                    name: 'headers',
                    label: _('HTTP headers'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.headers),
                    placeholder: 'Authorization: Bearer token',
                    help: _('One "Name: Value" header per line.'),
                    span: 2,
                },
                {
                    name: 'sources',
                    label: _('Extra sources'),
                    kind: 'textarea',
                    rows: 3,
                    value: joinLines(src.sources),
                    placeholder: 'https://example.com/extra.txt',
                    help: _('One URL or absolute path per line. Merged with URL.'),
                    span: 2,
                },
                {
                    name: 'select_tag',
                    label: _('Select tag (.dat)'),
                    kind: 'text',
                    value: src.select_tag || '',
                    placeholder: 'category-ru',
                },
                {
                    name: 'split_mode',
                    label: _('Split mode'),
                    kind: 'select',
                    value: src.split_mode || '',
                    options: [
                        { value: '', label: _('Default (all)') },
                        { value: 'domain', label: _('Domain only') },
                        { value: 'ip', label: _('IP only') },
                    ],
                },
                {
                    name: 'format_version',
                    label: _('Format version'),
                    kind: 'select',
                    value: src.format_version > 0 ? String(src.format_version) : '',
                    options: [
                        { value: '', label: _('Default') },
                        { value: '1', label: '1' },
                        { value: '2', label: '2' },
                        { value: '3', label: '3' },
                    ],
                },
                {
                    name: 'format_target',
                    label: _('Format target'),
                    kind: 'text',
                    value: src.format_target || '',
                    placeholder: _('dnsmasq upstream, nft set, or mihomo behavior'),
                },
                {
                    name: 'aggregate',
                    label: _('Aggregate CIDRs / dedup domains'),
                    kind: 'toggle',
                    value: !!src.aggregate,
                    span: 2,
                },
                {
                    name: 'attr_filter',
                    label: _('Attribute filter'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.attr_filter),
                    placeholder: '@cn\n@-ads',
                    help: _('One attribute token per line (@attr or @-attr).'),
                    span: 2,
                },
                {
                    name: 'include',
                    label: _('Include rules'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.include),
                    placeholder: 'domain:example.com',
                    help: _('One canonical rule per line appended after filtering.'),
                    span: 2,
                },
                {
                    name: 'exclude',
                    label: _('Exclude rules'),
                    kind: 'textarea',
                    rows: 2,
                    value: joinLines(src.exclude),
                    placeholder: 'full:skip.example.com',
                    help: _('One canonical rule per line removed from the list.'),
                    span: 2,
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
            var fverRaw = values.format_version;
            var payload = {
                name: values.name,
                enabled: !!values.enabled,
                type: values.type,
                url: values.url || '',
                path: values.path || '',
                tag: values.tag || '',
                interval: intervalRaw === null || intervalRaw === undefined || intervalRaw === ''
                    ? 0
                    : Number(intervalRaw),
                output_type: values.output_type,
                timezone: src.timezone || '',
                at: src.at || '',
                group: groupValue || '',
                proxy: values.proxy || '',
                user_agent: values.user_agent || '',
                headers: V.parseLines(values.headers),
                sources: V.parseLines(values.sources),
                select_tag: values.select_tag || '',
                attr_filter: V.parseLines(values.attr_filter),
                include: V.parseLines(values.include),
                exclude: V.parseLines(values.exclude),
                aggregate: !!values.aggregate,
                split_mode: values.split_mode || '',
                format_version: fverRaw === null || fverRaw === undefined || fverRaw === ''
                    ? 0
                    : Number(fverRaw),
                format_target: values.format_target || '',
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