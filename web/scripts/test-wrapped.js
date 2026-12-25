// scripts/test-wrapped.js
//
// Проверяет, что собранный dist/api.js имеет форму, которую
// LuCI сможет исполнить. Не проверяет поведение кода — это
// дело test.js в src/core/. Здесь только контракт формата:
//
//   - файл начинается с 'require rpc'; и 'require baseclass';
//   - тело исполняется функцией с rpc и baseclass в области
//     видимости;
//   - последний оператор — return, возвращающий результат
//     фабрики;
//   - фабрика возвращает то, что LuCI примет: наследника
//     baseclass (функцию-класс).

import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const apiPath = path.resolve(__dirname, '..', 'dist', 'api.js');

if (!fs.existsSync(apiPath)) {
    console.error('dist/api.js not found; run "npm run build:dev" first');
    process.exit(1);
}

const code = fs.readFileSync(apiPath, 'utf8');

// ─── форма ──────────────────────────────────────────────────────────

const firstLines = code
    .split('\n')
    .slice(0, 6)
    .filter((l) => l.trim().length > 0);

if (!firstLines[0].includes("'require rpc'")) {
    console.error("first line is not 'require rpc';");
    console.error('actual first lines:', firstLines);
    process.exit(1);
}
if (!firstLines[1].includes("'require baseclass'")) {
    console.error("second line is not 'require baseclass';");
    console.error('actual first lines:', firstLines);
    process.exit(1);
}
if (!/return\s+__luciFactory__\s*\(/.test(code.trimEnd())) {
    console.error('file does not end with a factory return');
    console.error('tail:', code.trimEnd().split('\n').slice(-5));
    process.exit(1);
}
if (!/\bvar\s+__luciFactory__\b/.test(code)) {
    console.error('__luciFactory__ is not declared as a var');
    console.error('check output.library in webpack.config.js');
    process.exit(1);
}

// ─── запуск ─────────────────────────────────────────────────────────

// Заглушки LuCI-рантайма. baseclass.extend возвращает функцию-
// конструктор, как это делает настоящий baseclass в LuCI.
const rpc = {
    declare: () => async () => ({ ok: true, data: {} }),
};
const baseclass = {
    extend: function (proto) {
        function Klass() {
            Object.assign(this, proto);
        }
        return Klass;
    },
};
const LuCI = { session: { getID: () => 'test-session' } };

let Klass;
try {
    // LuCI оборачивает тело файла в функцию с rpc, baseclass
    // и (в некоторых версиях) LuCI как параметрами.
    const fn = new Function('rpc', 'baseclass', 'LuCI', code);
    Klass = fn(rpc, baseclass, LuCI);
} catch (err) {
    console.error('wrapped file failed to execute:');
    console.error(err.stack || err);
    process.exit(1);
}

if (Klass === null || Klass === undefined) {
    console.error('factory returned', Klass);
    process.exit(1);
}
if (typeof Klass !== 'function') {
    console.error('factory returned non-function:', typeof Klass);
    console.error('LuCI requires a subclass created via baseclass.extend');
    process.exit(1);
}

// LuCI создаёт экземпляр сам. Проверим, что это вообще возможно.
let instance;
try {
    instance = new Klass();
} catch (err) {
    console.error('cannot instantiate returned class:');
    console.error(err.stack || err);
    process.exit(1);
}

if (typeof instance.planGroupOps !== 'function') {
    console.error('instance.planGroupOps is not a function');
    process.exit(1);
}
if (!instance.validators || !Array.isArray(instance.validators.OUTPUT_TYPES) ||
    instance.validators.OUTPUT_TYPES.indexOf('mrs') < 0) {
    console.error('instance.validators.OUTPUT_TYPES missing newer formats');
    process.exit(1);
}
if (!instance.configValidators || typeof instance.configValidators.validateConfig !== 'function') {
    console.error('instance.configValidators.validateConfig is not a function');
    process.exit(1);
}
if (!instance.ui || typeof instance.ui.renderConfigPage !== 'function') {
    console.error('instance.ui.renderConfigPage is not a function');
    process.exit(1);
}

console.log('ok: dist/api.js has the LuCI shape');
console.log('  factory returned: function (class)');
console.log('  instance keys:', Object.keys(instance));