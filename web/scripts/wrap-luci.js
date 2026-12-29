// scripts/wrap-luci.js
//
// Запускается после webpack. Читает .tmp/luci-bundle.js и
// записывает dist/api.js в формате, который LuCI-загрузчик
// распознаёт:
//
//     'require rpc';
//     'require baseclass';
//     <webpack-бандл>
//     ;
//     return __luciFactory__(rpc, baseclass);
//
// Первые две строки — директивы загрузчика. LuCI парсит их
// регулярками до выполнения файла и подгружает rpc и baseclass
// как переменные в область видимости. Последний оператор —
// return: LuCI забирает его результат как значение модуля.
//
// Файл валидирует форму вывода, но не поведение. Проверка
// того, что получившийся модуль работает, живёт в
// scripts/test-wrapped.js — она прогоняет dist/api.js через
// фейковый LuCI-рантайм.

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const webRoot = path.resolve(__dirname, '..');

const inputPath = path.join(webRoot, '.tmp', 'luci-bundle.js');
const outputDir = path.join(webRoot, 'dist');
const outputPath = path.join(outputDir, 'api.js');

// ─── вход ────────────────────────────────────────────────────────────

if (!fs.existsSync(inputPath)) {
    console.error('wrap-luci: input not found:', inputPath);
    console.error('           run "npm run build:dev" first');
    process.exit(1);
}

let bundle = fs.readFileSync(inputPath, 'utf8');

// ─── нормализация промежуточного файла ───────────────────────────────

// BOM. Webpack его не пишет, но текстовые редакторы иногда
// добавляют — уберём на всякий случай, чтобы 'require rpc'
// оказался физически первой строкой.
bundle = bundle.replace(/^\uFEFF/, '');

// Shebang. На бандле от Webpack его быть не может, но защита
// дешёвая.
bundle = bundle.replace(/^#!.*\n/, '');

// Source map. Если он есть — файл заканчивается комментарием,
// а не return, и LuCI не найдёт последний оператор.
bundle = bundle.replace(/\n?\/\/# sourceMappingURL=.*$/m, '');

// ─── LuCI-форма ──────────────────────────────────────────────────────

// Директивы загрузчика. Порядок важен только для читаемости:
// LuCI подгружает их все до выполнения тела. Каждая — на своей
// строке, ровно одна, в самом начале файла.
const styleDir = path.join(webRoot, 'src', 'style');
const cssFiles = fs.readdirSync(styleDir).filter((f) => f.endsWith('.css')).sort();
const cssHasher = crypto.createHash('sha256');
for (const f of cssFiles) {
    cssHasher.update(f);
    cssHasher.update('\0');
    cssHasher.update(fs.readFileSync(path.join(styleDir, f)));
    cssHasher.update('\0');
}
const cssHash = cssHasher.digest('hex').slice(0, 10);

const buildHasher = crypto.createHash('sha256');
buildHasher.update(bundle);
buildHasher.update('\0');
buildHasher.update(cssHash);
buildHasher.update('\0');
for (const sub of [
    path.join(webRoot, 'src', 'luci'),
    path.join(webRoot, 'src', 'luci', 'view'),
]) {
    if (!fs.existsSync(sub)) continue;
    const jsFiles = fs.readdirSync(sub).filter((f) => f.endsWith('.js') && f !== 'api.src.js').sort();
    for (const f of jsFiles) {
        buildHasher.update(f);
        buildHasher.update('\0');
        buildHasher.update(fs.readFileSync(path.join(sub, f)));
        buildHasher.update('\0');
    }
}
const buildHash = buildHasher.digest('hex').slice(0, 10);

const header = [
    "'require rpc';",
    "'require baseclass';",
    "var __gmgCssHash__ = '" + cssHash + "';",
    "var __gmgBuildHash__ = '" + buildHash + "';",
].join('\n');

// Футер. __luciFactory__ — это переменная, которую Webpack
// создал из output.library.name. Она существует в глобальной
// (для данного файла) области видимости как обычная var.
//
// rpc приходит как параметры LuCI-обёртки, которая
// оборачивает этот файл в new Function. Поэтому футер может
// ссылаться на них напрямую.
//
// Точка с запятой перед return — страховка от случая, когда
// бандл заканчивается IIFE без завершающей ; (Webpack обычно
// ставит, но полагаться на это не стоит).
const footer = [
    ';',
    'return __luciFactory__(rpc, baseclass);',
].join('\n');

const wrapped = header + '\n' + bundle + '\n' + footer + '\n';

// ─── самопроверка ────────────────────────────────────────────────────

// Валидация формы до записи. Если что-то из этого не выполняется,
// файл уедет на роутер, LuCI молча откажется его грузить, и
// причину придётся искать в браузере. Лучше — здесь.

if (!wrapped.startsWith("'require rpc';")) {
    console.error('wrap-luci: header lost — file does not start with require directive');
    process.exit(1);
}

const trimmed = wrapped.trimEnd();
if (!/return\s+__luciFactory__\s*\(/.test(trimmed)) {
    console.error('wrap-luci: footer lost — file does not end with factory return');
    process.exit(1);
}

if (!/\bvar\s+__luciFactory__\b/.test(bundle)) {
    console.error('wrap-luci: __luciFactory__ is not declared as a var');
    console.error('           check output.library in webpack.config.js');
    process.exit(1);
}

// ─── запись ──────────────────────────────────────────────────────────

fs.mkdirSync(outputDir, { recursive: true });
fs.writeFileSync(outputPath, wrapped, 'utf8');
fs.writeFileSync(path.join(outputDir, 'build-hash.txt'), buildHash + '\n', 'utf8');

const lines = wrapped.split('\n').length;
const bytes = Buffer.byteLength(wrapped, 'utf8');

console.log(
    'wrap-luci: wrote ' +
        path.relative(webRoot, outputPath) +
        ' (' +
        lines +
        ' lines, ' +
        bytes +
        ' bytes)'
);