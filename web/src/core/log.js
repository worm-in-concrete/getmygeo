// src/core/log.js
//
// Логирование ядра.
//
// Одна точка вывода. Ядро зовёт log.debug/info/warn/error
// вместо console.log — тогда место, куда уходят строки,
// меняется здесь, а не в десяти файлах.
//
// Уровни: debug < info < warn < error. По умолчанию warn,
// чтобы в проде не спамить. Вьюха включает debug одной
// строкой — log.setLevel('debug') в load() — и видит всё,
// что делает ядро.
//
// Формат: префикс [getmygeo], дальше по обстоятельствам.
// Многострочных сообщений нет — стек трейсы и объекты
// оставляют в console как есть, единственное что добавляется
// префикс, по которому их потом можно фильтровать.

const LEVELS = {
    debug: 10,
    info: 20,
    warn: 30,
    error: 40,
    silent: 100,
};

let current = LEVELS.warn;

function enabled(level) {
    return LEVELS[level] >= current;
}

// Вывод идёт через console.<method> с двумя ведущими аргументами:
// префикс и имя уровня. В инструментах разработчика это позволяет
// фильтровать по строке "getmygeo" или по уровню, не заглядывая
// в код.
function emit(method, level, args) {
    if (!enabled(level)) return;
    if (typeof console === 'undefined' || !console[method]) return;
    console[method].apply(console, ['[getmygeo]', level].concat(args));
}

export function setLevel(name) {
    if (!(name in LEVELS)) {
        throw new Error('log: unknown level ' + JSON.stringify(name));
    }
    current = LEVELS[name];
}

export function getLevel() {
    for (const name in LEVELS) {
        if (LEVELS[name] === current) return name;
    }
    return 'unknown';
}

export function debug() { emit('log',   'debug', Array.prototype.slice.call(arguments)); }
export function info()  { emit('info',  'info',  Array.prototype.slice.call(arguments)); }
export function warn()  { emit('warn',  'warn',  Array.prototype.slice.call(arguments)); }
export function error() { emit('error', 'error', Array.prototype.slice.call(arguments)); }