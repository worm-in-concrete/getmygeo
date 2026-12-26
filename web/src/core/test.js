// test.js — тесты ядра getmygeo на встроенных модулях Node.
//
// Запуск: node test.js
//
// Тесты нарочно не используют внешних библиотек. Node 24 умеет
// всё нужное: ESM, top-level await, assert/strict. Если тест
// падает — печатается стек и скрипт завершается с кодом 1.

import assert from 'node:assert/strict';

import { decode, encode } from './envelope.js';
import { createPoller } from './poller.js';
import { createTasks } from './tasks.js';
import { createEngine } from './engine.js';
import {
    OUTPUT_TYPES,
    parseLines,
    splitSources,
    validateAttrFilter,
    validateFormatTarget,
    validateFormatVersion,
    validateHeaders,
    validateInterval,
    validateList,
    validateOutputType,
    validatePath,
    validateProxy,
    validateSources,
    validateSplitMode,
    validateUrl,
} from './list-validators.js';
import { planGroupOps } from './groups.js';
import {
    parsePathList,
    serializePathList,
    parseTokenList,
    validateGlobal,
    validateSandbox,
    validateHook,
    validateConfig,
    hasRestartRequiredChanges,
    DEFAULT_GLOBAL,
    DEFAULT_SANDBOX,
} from './config-validators.js';

// ─── мини-runner ──────────────────────────────────────────────────────

let passed = 0;
let failed = 0;
const failures = [];

async function test(name, fn) {
    try {
        await fn();
        passed++;
        console.log('  ok    ' + name);
    } catch (err) {
        failed++;
        failures.push({ name, err });
        console.log('  FAIL  ' + name);
    }
}

function section(name) {
    console.log('\n== ' + name + ' ==');
}

// Хелпер: заведомо валидное событие, от которого можно
// отталкиваться в отдельных тестах через переопределения.
function validEvent(overrides = {}) {
    return {
        ts: 1790096063,
        state: 'running',
        task: 'list.update',
        payload: { name: 'discord' },
        ...overrides,
    };
}

// Небольшая пауза для async-тестов поллера.
function sleep(ms) {
    return new Promise((r) => setTimeout(r, ms));
}

// ─── envelope: decode ─────────────────────────────────────────────────

section('envelope: decode');

await test('валидный конверт разбирается', () => {
    const e = decode(validEvent());
    assert.equal(e.ts, 1790096063);
    assert.equal(e.state, 'running');
    assert.equal(e.task, 'list.update');
    assert.deepEqual(e.payload, { name: 'discord' });
});

await test('payload: null становится пустым объектом', () => {
    const e = decode(validEvent({ payload: null }));
    assert.deepEqual(e.payload, {});
});

await test('отсутствующее поле — ошибка', () => {
    const bad = validEvent();
    delete bad.state;
    assert.throws(() => decode(bad), /missing field/);
});

await test('ts строкой — ошибка', () => {
    assert.throws(
        () => decode(validEvent({ ts: '1790' })),
        /ts must be a number/,
    );
});

await test('state числом — ошибка', () => {
    assert.throws(
        () => decode(validEvent({ state: 42 })),
        /state must be a string/,
    );
});

await test('task null — ошибка', () => {
    assert.throws(
        () => decode(validEvent({ task: null })),
        /task must be a string/,
    );
});

await test('payload массивом — ошибка', () => {
    assert.throws(
        () => decode(validEvent({ payload: [] })),
        /payload must be an object/,
    );
});

await test('payload строкой — ошибка', () => {
    assert.throws(
        () => decode(validEvent({ payload: 'x' })),
        /payload must be an object/,
    );
});

await test('null вместо объекта — ошибка', () => {
    assert.throws(() => decode(null), /expected object/);
});

await test('массив вместо объекта — ошибка', () => {
    assert.throws(() => decode([]), /expected object/);
});

await test('число вместо объекта — ошибка', () => {
    assert.throws(() => decode(42), /expected object/);
});

await test('неизвестное поле игнорируется', () => {
    const e = decode(validEvent({ extra: 'something' }));
    assert.equal(e.extra, undefined);
    // Известные поля не пострадали.
    assert.equal(e.task, 'list.update');
});

// ─── envelope: encode ────────────────────────────────────────────────

section('envelope: encode');

await test('encode → decode возвращает исходное', () => {
    const orig = validEvent();
    const back = decode(encode(orig));
    assert.deepEqual(back, orig);
});

await test('encode без payload даёт пустой объект', () => {
    const e = encode({ ts: 1, state: 'info', task: 'x' });
    assert.deepEqual(e.payload, {});
});

await test('encode сохраняет payload как есть', () => {
    const e = encode({
        ts: 1,
        state: 'running',
        task: 'list.update',
        payload: { name: 'discord', phase: 'download' },
    });
    assert.deepEqual(e.payload, { name: 'discord', phase: 'download' });
});

// ─── tasks ───────────────────────────────────────────────────────────

section('tasks');

await test('create увеличивает размер', () => {
    const t = createTasks();
    assert.equal(t.size(), 0);
    t.create('list.update', { name: 'discord' }, () => {});
    assert.equal(t.size(), 1);
});

await test('create дедуплицирует по tag и payload', () => {
    const t = createTasks();
    const a = t.create('list.update', { name: 'discord' }, () => {});
    const b = t.create('list.update', { name: 'discord' }, () => {});
    assert.equal(a, b);
    assert.equal(t.size(), 1);
});

await test('порядок ключей не влияет на дедупликацию', () => {
    const t = createTasks();
    const a = t.create('list.update', { name: 'discord', force: true }, () => {});
    const b = t.create('list.update', { force: true, name: 'discord' }, () => {});
    assert.equal(a, b);
    assert.equal(t.size(), 1);
});

await test('разные теги — разные задачи', () => {
    const t = createTasks();
    t.create('list.update', { name: 'discord' }, () => {});
    t.create('list.inspect', { name: 'discord' }, () => {});
    assert.equal(t.size(), 2);
});

await test('разные payload — разные задачи', () => {
    const t = createTasks();
    t.create('list.update', { name: 'discord' }, () => {});
    t.create('list.update', { name: 'youtube' }, () => {});
    assert.equal(t.size(), 2);
});

await test('remove удаляет задачу', () => {
    const t = createTasks();
    const task = t.create('list.update', { name: 'discord' }, () => {});
    t.remove(task);
    assert.equal(t.size(), 0);
});

await test('remove идемпотентен', () => {
    const t = createTasks();
    const task = t.create('list.update', { name: 'discord' }, () => {});
    t.remove(task);
    t.remove(task);
    assert.equal(t.size(), 0);
});

await test('remove не трогает чужую задачу', () => {
    const t = createTasks();
    const a = t.create('list.update', { name: 'discord' }, () => {});
    const b = t.create('list.update', { name: 'youtube' }, () => {});
    t.remove(a);
    assert.equal(t.size(), 1);
    // b остаётся и находится.
    assert.equal(t.match('list.update', { name: 'youtube' }), b);
});

await test('match находит задачу по подмножеству payload', () => {
    const t = createTasks();
    const task = t.create('list.update', { name: 'discord' }, () => {});
    const m = t.match('list.update', {
        name: 'discord',
        phase: 'download',
        caller: 'socket(root)',
    });
    assert.equal(m, task);
});

await test('match возвращает null при другом теге', () => {
    const t = createTasks();
    t.create('list.update', { name: 'discord' }, () => {});
    assert.equal(t.match('list.inspect', { name: 'discord' }), null);
});

await test('match возвращает null при другом значении поля', () => {
    const t = createTasks();
    t.create('list.update', { name: 'discord' }, () => {});
    assert.equal(t.match('list.update', { name: 'youtube' }), null);
});

await test('match возвращает null когда у сервера нет поля клиента', () => {
    const t = createTasks();
    t.create('list.update', { name: 'discord', force: true }, () => {});
    assert.equal(t.match('list.update', { name: 'discord' }), null);
});

await test('пустой payload матчится любым серверным payload того же тега', () => {
    const t = createTasks();
    const task = t.create('list.update_all', {}, () => {});
    assert.equal(t.match('list.update_all', { started: 3, skipped: 1 }), task);
});

await test('undefined-поля игнорируются при матче', () => {
    const t = createTasks();
    const task = t.create('x', { a: 1, b: undefined }, () => {});
    assert.equal(t.match('x', { a: 1, c: 2 }), task);
});

await test('вложенные объекты матчатся рекурсивно', () => {
    const t = createTasks();
    const task = t.create('x', { a: { b: 1 } }, () => {});
    assert.equal(t.match('x', { a: { b: 1, c: 2 }, d: 3 }), task);
    assert.equal(t.match('x', { a: { b: 2 } }), null);
});

await test('массивы матчатся по длине и элементам', () => {
    const t = createTasks();
    const task = t.create('x', { list: [1, 2] }, () => {});
    assert.equal(t.match('x', { list: [1, 2], extra: true }), task);
    assert.equal(t.match('x', { list: [1, 2, 3] }), null);
    assert.equal(t.match('x', { list: [1, 99] }), null);
});

await test('типы различаются: 1 !== "1"', () => {
    const t = createTasks();
    t.create('x', { v: 1 }, () => {});
    assert.equal(t.match('x', { v: '1' }), null);
});

section('tasks: TTL');

await test('задача истекает по TTL и не матчится', () => {
    let t = 1000;
    const tasks = createTasks({ ttl: 100, now: () => t });
    const task = tasks.create('x', { a: 1 }, () => {});
    assert.equal(tasks.match('x', { a: 1 }), task);

    t += 50;
    assert.equal(tasks.match('x', { a: 1 }), task);

    t += 100;
    // TTL истёк — match уже не находит, даже без sweep.
    assert.equal(tasks.match('x', { a: 1 }), null);
    // И size при следующем вызове тоже ноль.
    assert.equal(tasks.size(), 0);
});

await test('onExpire вызывается при sweep', () => {
    let t = 1000;
    const expired = [];
    const tasks = createTasks({
        ttl: 100,
        now: () => t,
        onExpire: (task) => expired.push(task),
    });
    const task = tasks.create('x', { a: 1 }, () => {});
    t += 200;
    // Sweep запускается при create следующей задачи.
    tasks.create('y', { b: 2 }, () => {});
    assert.equal(expired.length, 1);
    assert.equal(expired[0], task);
});

await test('sweep() можно вызвать вручную', () => {
    let t = 1000;
    const expired = [];
    const tasks = createTasks({
        ttl: 100,
        now: () => t,
        onExpire: (task) => expired.push(task),
    });
    tasks.create('x', { a: 1 }, () => {});
    t += 200;
    tasks.sweep();
    assert.equal(expired.length, 1);
    assert.equal(tasks.size(), 0);
});

await test('повторный create обновляет expiresAt', () => {
    let t = 1000;
    const tasks = createTasks({ ttl: 100, now: () => t });
    const a = tasks.create('x', { a: 1 }, () => {});

    t += 80;
    const b = tasks.create('x', { a: 1 }, () => {});
    assert.equal(a, b, 'тот же таск возвращён');

    // Прошло бы уже 180, но deadline обновлён на 80+100 = 180.
    t += 50;
    assert.equal(tasks.match('x', { a: 1 }), a, 'задача ещё жива');

    t += 100;
    assert.equal(tasks.match('x', { a: 1 }), null);
});

await test('createTasks валидирует ttl', () => {
    assert.throws(() => createTasks({ ttl: 0 }), /ttl/);
    assert.throws(() => createTasks({ ttl: -1 }), /ttl/);
});

section('engine: ошибки и порядок');

await test('падение dispatch не рушит батч', () => {
    const tasks = createTasks();
    const errors = [];
    let good = 0;
    let bad = 0;

    const sink = {
        match: () => ['el1', 'el2', 'el3'],
        dispatch: (el, event) => {
            bad++; // Считаем вызов ДО того, как упадем по ошибке
            if (el === 'el2') throw new Error('boom');
            if (el === 'el1') good++;
            if (el === 'el3') good++;
        },
    };

    const engine = createEngine({
        tasks,
        sink,
        onError: (err, ctx) => errors.push({ err, ctx }),
    });

    engine.handleEvent(validEvent());

    assert.equal(bad, 3); // Теперь тут честно будет 3
    assert.equal(good, 2);
    assert.equal(errors.length, 1);
    assert.equal(errors[0].ctx.kind, 'dispatch');
    assert.equal(errors[0].ctx.element, 'el2');
});

await test('падение handler не рушит батч', () => {
    const tasks = createTasks();
    const errors = [];

    tasks.create('list.update', { name: 'discord' }, () => {
        throw new Error('handler exploded');
    });

    const sink = { match: () => [], dispatch: () => {} };
    const engine = createEngine({
        tasks,
        sink,
        onError: (err, ctx) => errors.push({ err, ctx }),
    });

    engine.handleEvent(validEvent());

    assert.equal(errors.length, 1);
    assert.equal(errors[0].ctx.kind, 'handler');
    assert.equal(errors[0].err.message, 'handler exploded');
});

await test('dispatch вызывается в порядке событий', () => {
    const tasks = createTasks();
    const seen = [];

    const sink = {
        match: () => ['el'],
        dispatch: (_el, event) => seen.push(event.payload.phase),
    };

    const engine = createEngine({ tasks, sink });

    engine.handleBatch([
        validEvent({ payload: { name: 'discord', phase: 'download' } }),
        validEvent({ payload: { name: 'discord', phase: 'convert' } }),
        validEvent({ payload: { name: 'discord', phase: 'deploy' } }),
    ]);

    assert.deepEqual(seen, ['download', 'convert', 'deploy']);
});

await test('без onError падение dispatch проглатывается молча', () => {
    const tasks = createTasks();
    const sink = {
        match: () => ['el'],
        dispatch: () => { throw new Error('silent'); },
    };
    const engine = createEngine({ tasks, sink });
    // Не должно бросить.
    engine.handleEvent(validEvent());
});

// ─── engine ──────────────────────────────────────────────────────────

section('engine');

// Фиктивный DOM-адаптер. Возвращает один фиксированный элемент
// на пару (list.update, discord) и записывает все dispatch.
function makeSink() {
    const dispatched = [];
    return {
        dispatched,
        sink: {
            match: (tag, payload) => {
                if (tag === 'list.update' && payload.name === 'discord') {
                    return ['el-tile-discord'];
                }
                return [];
            },
            dispatch: (el, event) => dispatched.push({ el, event }),
        },
    };
}

await test('событие без задачи всё равно уходит в sink', () => {
    const tasks = createTasks();
    const { dispatched, sink } = makeSink();
    const engine = createEngine({ tasks, sink });
    engine.handleEvent(validEvent());
    assert.equal(dispatched.length, 1);
    assert.equal(dispatched[0].el, 'el-tile-discord');
});

await test('событие с матчащейся задачей зовёт handler', () => {
    const tasks = createTasks();
    const { sink } = makeSink();
    const engine = createEngine({ tasks, sink });
    let handled = null;
    tasks.create('list.update', { name: 'discord' }, (task, event) => {
        handled = event;
    });
    engine.handleEvent(validEvent());
    assert.ok(handled !== null);
    assert.equal(handled.state, 'running');
});

await test('handler и sink оба срабатывают на одном событии', () => {
    const tasks = createTasks();
    const { dispatched, sink } = makeSink();
    const engine = createEngine({ tasks, sink });
    let handled = false;
    tasks.create('list.update', { name: 'discord' }, () => {
        handled = true;
    });
    engine.handleEvent(validEvent());
    assert.equal(handled, true);
    assert.equal(dispatched.length, 1);
});

await test('handler не зовётся при другом payload', () => {
    const tasks = createTasks();
    const { sink } = makeSink();
    const engine = createEngine({ tasks, sink });
    let called = false;
    tasks.create('list.update', { name: 'youtube' }, () => {
        called = true;
    });
    engine.handleEvent(
        validEvent({ payload: { name: 'discord', phase: 'download' } }),
    );
    assert.equal(called, false);
});

await test('handleBatch обрабатывает все события', () => {
    const tasks = createTasks();
    const { dispatched, sink } = makeSink();
    const engine = createEngine({ tasks, sink });
    const events = [
        validEvent(),
        validEvent({
            state: 'success',
            payload: { name: 'discord', phase: 'deploy' },
        }),
    ];
    engine.handleBatch(events);
    assert.equal(dispatched.length, 2);
});

await test('handleBatch с пустым массивом ничего не делает', () => {
    const tasks = createTasks();
    const { dispatched, sink } = makeSink();
    const engine = createEngine({ tasks, sink });
    engine.handleBatch([]);
    assert.equal(dispatched.length, 0);
});

await test('engine требует tasks', () => {
    const { sink } = makeSink();
    assert.throws(() => createEngine({ tasks: null, sink }), /tasks/);
});

await test('engine требует sink', () => {
    const tasks = createTasks();
    assert.throws(() => createEngine({ tasks, sink: null }), /sink/);
});

await test('engine требует sink с match и dispatch', () => {
    const tasks = createTasks();
    assert.throws(
        () => createEngine({ tasks, sink: { match: () => [] } }),
        /sink/,
    );
});

// ─── poller ──────────────────────────────────────────────────────────

section('poller');

await test('поллер доставляет батчи по порядку', async () => {
    const batches = [
        { entries: [validEvent()], newSession: false },
        {
            entries: [validEvent({ state: 'success' })],
            newSession: false,
        },
    ];
    let idx = 0;
    const got = [];
    let poller;
    poller = createPoller({
        wait: async () => {
            if (idx < batches.length) return batches[idx++];
            // После всех батчей зависаем, чтобы не крутиться
            // в busy loop. Реальный wait тоже висит до timeout.
            return new Promise(() => {});
        },
        onBatch: (events) => {
            got.push(...events);
            if (got.length >= 2) poller.stop();
        },
    });
    poller.start();
    await sleep(100);
    assert.equal(got.length, 2);
    assert.equal(got[0].state, 'running');
    assert.equal(got[1].state, 'success');
});

await test('поллер пропускает пустые батчи', async () => {
    let calls = 0;
    const got = [];
    let poller;
    poller = createPoller({
        wait: async () => {
            calls++;
            if (calls === 1) return { entries: [], newSession: false };
            if (calls === 2) {
                return { entries: [validEvent()], newSession: false };
            }
            return new Promise(() => {});
        },
        onBatch: (events) => {
            got.push(...events);
            poller.stop();
        },
    });
    poller.start();
    await sleep(100);
    // onBatch не звался на пустом батче, got содержит только
    // события второго батча.
    assert.equal(got.length, 1);
});

await test('поллер переживает ошибки wait и зовёт onError', async () => {
    let calls = 0;
    const errors = [];
    const got = [];
    let poller;
    poller = createPoller({
        wait: async () => {
            calls++;
            if (calls === 1) throw new Error('boom');
            return { entries: [validEvent()], newSession: false };
        },
        onBatch: (events) => {
            got.push(...events);
            poller.stop();
        },
        onError: (err) => errors.push(err),
        minBackoff: 5,
        maxBackoff: 5,
    });
    poller.start();
    await sleep(100);
    assert.equal(errors.length, 1);
    assert.equal(errors[0].message, 'boom');
    assert.equal(got.length, 1);
});

await test('поллер скипает битые записи, остальные проходят', async () => {
    const got = [];
    const errors = [];
    let poller;
    poller = createPoller({
        wait: async () => {
            return {
                entries: [
                    validEvent(),
                    // Битая: не хватает state, task, payload.
                    { ts: 'x' },
                    validEvent({ state: 'success' }),
                ],
                newSession: false,
            };
        },
        onBatch: (events) => {
            got.push(...events);
            poller.stop();
        },
        onError: (err) => errors.push(err),
    });
    poller.start();
    await sleep(100);
    assert.equal(got.length, 2);
    assert.equal(errors.length, 1);
});

await test('stop останавливает цикл, больше wait не вызывается', async () => {
    let calls = 0;
    const got = [];
    let poller;
    poller = createPoller({
        wait: async () => {
            calls++;
            return { entries: [validEvent()], newSession: false };
        },
        onBatch: (events) => {
            got.push(...events);
            poller.stop();
        },
    });
    poller.start();
    await sleep(50);
    const callsAfterStop = calls;
    await sleep(50);
    assert.equal(calls, callsAfterStop);
    assert.equal(got.length, 1);
});

await test('start идемпотентен', async () => {
    let calls = 0;
    let poller;
    poller = createPoller({
        wait: async () => {
            calls++;
            return new Promise(() => {});
        },
        onBatch: () => {},
    });
    poller.start();
    poller.start();
    poller.start();
    await sleep(30);
    poller.stop();
    assert.equal(calls, 1);
});

await test('setSession виден следующему вызову wait', async () => {
    const seen = [];
    let poller;
    poller = createPoller({
        wait: async (sid) => {
            seen.push(sid);
            if (seen.length >= 2) {
                poller.stop();
            }
            // Возвращаем пустой батч, чтобы поллер сразу переходил к следующему loop(),
            // но даем задержку, чтобы основной поток теста успел вызвать setSession.
            return new Promise((resolve) => {
                setTimeout(
                    () => resolve({ entries: [], newSession: false }),
                    20,
                );
            });
        },
        onBatch: () => {},
    });

    poller.setSession(42);
    poller.start();
    
    // Даем первому циклу гарантированно запуститься с ID 42,
    // но меняем ID на 99 до того, как завершится таймаут в 20мс
    await sleep(5);
    poller.setSession(99);
    
    // Ждем, пока отработают оба вызова wait
    await sleep(60);
    
    assert.ok(seen.includes(42));
    assert.ok(seen.includes(99));
});


await test('start после stop снова запускает цикл', async () => {
    let calls = 0;
    let poller;
    poller = createPoller({
        wait: async () => {
            calls++;
            return new Promise(() => {});
        },
        onBatch: () => {},
    });
    poller.start();
    await sleep(20);
    const afterFirst = calls;
    poller.stop();
    await sleep(20);
    poller.start();
    await sleep(20);
    poller.stop();
    assert.ok(calls > afterFirst, 'после restart wait снова вызывается');
});

await test('поллер требует wait', () => {
    assert.throws(
        () => createPoller({ wait: null, onBatch: () => {} }),
        /wait/,
    );
});

await test('поллер требует onBatch', () => {
    assert.throws(
        () => createPoller({ wait: () => {}, onBatch: null }),
        /onBatch/,
    );
});

await test('поллер безопасно обрабатывает null/undefined результат wait', async () => {
    let calls = 0;
    const errors = [];
    let poller;
    poller = createPoller({
        wait: async () => {
            calls++;
            if (calls === 1) return null;
            if (calls === 2) return undefined;
            poller.stop();
            return { entries: [], newSession: false };
        },
        onBatch: () => {},
        onError: (err) => errors.push(err),
    });
    poller.start();
    await sleep(50);
    assert.equal(errors.length, 0);
    assert.ok(calls >= 2);
});

await test('поллер вызывает onNewSession при newSession: true', async () => {
    let notified = 0;
    let poller;
    poller = createPoller({
        wait: async () => {
            return { entries: [], newSession: true };
        },
        onBatch: () => {},
        onNewSession: () => {
            notified++;
            poller.stop();
        },
    });
    poller.start();
    await sleep(50);
    assert.equal(notified, 1);
});

section('validators');

await test('validateInterval принимает только положительные целые', () => {
    assert.equal(validateInterval(''), null);
    assert.equal(validateInterval(null), null);
    assert.equal(validateInterval(60), null);
    assert.equal(validateInterval('60'), null);
    assert.ok(validateInterval('60abc'));
    assert.ok(validateInterval('12.5'));
    assert.ok(validateInterval('0'));
    assert.ok(validateInterval('-5'));
    assert.ok(validateInterval(0));
    assert.ok(validateInterval(1.5));
});

await test('validatePath отклоняет .. traversal', () => {
    assert.equal(validatePath('/usr/share/dae/geosite.dat', ['/usr/share/dae']), null);
    assert.ok(validatePath('/usr/share/dae/../etc/passwd', ['/usr/share/dae']));
    assert.ok(validatePath('/usr/share/dae/..', ['/usr/share/dae']));
    assert.ok(validatePath('/etc/passwd', ['/usr/share/dae']));
});

await test('validateOutputType принимает все 9 форматов бэкенда', () => {
    const expected = ['plain', 'dat', 'srs', 'mrs', 'json', 'dnsmasq', 'nftables', 'adblock', 'mihomo'];
    assert.deepEqual(OUTPUT_TYPES, expected);
    for (const fmt of expected) {
        assert.equal(validateOutputType(fmt), null, fmt);
    }
    assert.ok(validateOutputType('yaml'));
    assert.ok(validateOutputType(''));
});

section('planGroupOps');

await test('удаление и пересоздание того же имени идёт в порядке delete -> create', () => {
    const ops = planGroupOps({
        groups: [
            { original: 'foo', name: 'foo', deleted: true, members: [] },
            { original: null, name: 'foo', deleted: false, members: ['a'] },
        ],
        ungrouped: { isUngrouped: true, members: ['b'] },
        listsByName: {
            a: { info: { name: 'a', enabled: true, type: 'ip', url: 'https://x', output_type: 'dat' }, originalGroup: 'foo' },
            b: { info: { name: 'b', enabled: true, type: 'ip', url: 'https://y', output_type: 'dat' }, originalGroup: 'foo' },
        },
    });
    assert.deepEqual(ops.map((o) => o.tag), ['group.delete', 'group.create', 'list.set']);
    assert.equal(ops[0].payload.name, 'foo');
    assert.equal(ops[1].payload.name, 'foo');
    assert.equal(ops[2].payload.name, 'a');
    assert.equal(ops[2].payload.group, 'foo');
});

await test('переименование foo->bar и создание нового foo не конфликтует', () => {
    const ops = planGroupOps({
        groups: [
            { original: 'foo', name: 'bar', deleted: false, members: [] },
            { original: null, name: 'foo', deleted: false, members: [] },
        ],
        ungrouped: { isUngrouped: true, members: [] },
        listsByName: {},
    });
    assert.deepEqual(ops.map((o) => o.tag), ['group.set', 'group.create']);
    assert.deepEqual(ops[0].payload, { name: 'foo', new_name: 'bar' });
    assert.deepEqual(ops[1].payload, { name: 'foo' });
});

await test('обмен именами A<->B использует временное имя', () => {
    const ops = planGroupOps({
        groups: [
            { original: 'A', name: 'B', deleted: false, members: [] },
            { original: 'B', name: 'A', deleted: false, members: [] },
        ],
        ungrouped: { isUngrouped: true, members: [] },
        listsByName: {},
    });
    assert.ok(ops.every((o) => o.tag === 'group.set'));
    assert.equal(ops.length, 4);
    assert.ok(ops[0].payload.new_name.startsWith('__gmg_tmp_'));
    assert.ok(ops[1].payload.new_name.startsWith('__gmg_tmp_'));
    assert.equal(ops[2].payload.new_name, 'B');
    assert.equal(ops[3].payload.new_name, 'A');
});

await test('удаление A и переименование B->A не требует временного имени', () => {
    const ops = planGroupOps({
        groups: [
            { original: 'A', name: 'A', deleted: true, members: [] },
            { original: 'B', name: 'A', deleted: false, members: ['x'] },
        ],
        ungrouped: { isUngrouped: true, members: [] },
        listsByName: {
            x: { info: { name: 'x', enabled: true, type: 'ip', url: 'https://x', output_type: 'mrs' }, originalGroup: 'A' },
        },
    });
    assert.deepEqual(ops.map((o) => o.tag), ['group.delete', 'group.set', 'list.set']);
    assert.deepEqual(ops[1].payload, { name: 'B', new_name: 'A' });
    assert.equal(ops[2].payload.output_type, 'mrs');
    assert.equal(ops[2].payload.group, 'A');
});

await test('перенос из удалённой группы в переименованную сохраняет новый целевой group', () => {
    const ops = planGroupOps({
        groups: [
            { original: 'old', name: 'old', deleted: true, members: [] },
            { original: 'src', name: 'dst', deleted: false, members: ['l1'] },
        ],
        ungrouped: { isUngrouped: true, members: [] },
        listsByName: {
            l1: { info: { name: 'l1', enabled: false, type: 'domain', url: 'https://x', output_type: 'json' }, originalGroup: 'old' },
        },
    });
    assert.deepEqual(ops.map((o) => o.tag), ['group.delete', 'group.set', 'list.set']);
    assert.equal(ops[2].payload.group, 'dst');
    assert.equal(ops[2].payload.enabled, false);
    assert.equal(ops[2].payload.type, 'domain');
});

// ─── config-validators ───────────────────────────────────────────────

section('config-validators');

await test('parsePathList поддерживает запятые, переносы и массивы', () => {
    assert.deepEqual(
        parsePathList('/usr/share/v2ray/, /etc/dae'),
        ['/usr/share/v2ray', '/etc/dae'],
    );
    assert.deepEqual(
        parsePathList(['/etc/getmygeo/input/', '/opt/lists\n/srv/geo']),
        ['/etc/getmygeo/input', '/opt/lists', '/srv/geo'],
    );
    assert.equal(serializePathList(['/a/', '/b']), '/a,/b');
    assert.deepEqual(parseTokenList('a, b\nc'), ['a', 'b', 'c']);
});

await test('validateGlobal принимает дефолты и ловит неверные поля', () => {
    assert.deepEqual(validateGlobal(DEFAULT_GLOBAL), {});
    const errs = validateGlobal({
        ...DEFAULT_GLOBAL,
        update_interval: 0,
        retries: 11,
        max_drop_pct: 100,
        proxy: 'bad-proxy',
        timezone: 'No/SuchZone',
    });
    assert.ok(errs.update_interval);
    assert.ok(errs.retries);
    assert.ok(errs.max_drop_pct);
    assert.ok(errs.proxy);
    assert.ok(errs.timezone);
});

await test('validateSandbox требует обязательные пути и разрешает пустой input', () => {
    assert.deepEqual(validateSandbox(DEFAULT_SANDBOX), {});
    const errs = validateSandbox({
        path_output_dir: [],
        path_configs_dir: ['relative/path'],
        path_input_dir: ['/etc/getmygeo/../secret'],
        path_tmp_dir: ['/tmp/a,b'],
        path_state_dir: ['/var/lib/getmygeo'],
    });
    assert.ok(errs.path_output_dir);
    assert.ok(errs.path_configs_dir);
    assert.ok(errs.path_input_dir);
    assert.ok(errs.path_tmp_dir);
    assert.equal(errs.path_state_dir, undefined);
});

await test('validateHook проверяет service, dae, shell и script', () => {
    assert.deepEqual(validateHook({
        name: 'reload_dns', enabled: true, type: 'service', target: 'dnsmasq', action: 'reload', debounce: 3,
    }), {});
    assert.ok(validateHook({
        name: 'bad_dae', enabled: true, type: 'dae', action: 'stop', debounce: 0,
    }).action);
    assert.ok(validateHook({
        name: 'bad_shell', enabled: true, type: 'shell', command: '   ', debounce: 0,
    }).command);
    assert.ok(validateHook({
        name: 'bad_script', enabled: true, type: 'script', target: '', debounce: 0,
    }).target);
});

await test('validateConfig ловит дублирующиеся имена хуков', () => {
    const res = validateConfig({
        global: DEFAULT_GLOBAL,
        sandbox: DEFAULT_SANDBOX,
        hooks: [
            { name: 'h1', type: 'dae', action: 'reload', debounce: 1 },
            { name: 'h1', type: 'dae', action: 'restart', debounce: 1 },
        ],
    });
    assert.equal(res.valid, false);
    assert.equal(res.errors.hooks[1].name, 'duplicate hook name');
});

await test('hasRestartRequiredChanges реагирует только на daemon_user и sandbox', () => {
    const base = { global: { ...DEFAULT_GLOBAL }, sandbox: { ...DEFAULT_SANDBOX } };
    assert.equal(hasRestartRequiredChanges(base, {
        global: { ...DEFAULT_GLOBAL, debug: true, update_interval: 60 },
        sandbox: { ...DEFAULT_SANDBOX },
    }), false);
    assert.equal(hasRestartRequiredChanges(base, {
        global: { ...DEFAULT_GLOBAL, daemon_user: 'nobody' },
        sandbox: { ...DEFAULT_SANDBOX },
    }), true);
    assert.equal(hasRestartRequiredChanges(base, {
        global: { ...DEFAULT_GLOBAL },
        sandbox: { ...DEFAULT_SANDBOX, path_input_dir: ['/etc/getmygeo/input'] },
    }), true);
});

// ─── list-validators (Phase 2–4) ────────────────────────────────────

await test('parseLines и validateUrl с sources', () => {
    assert.deepEqual(parseLines(' a \n\nb\r\n c '), ['a', 'b', 'c']);
    assert.equal(validateUrl('', ['https://example.com/a.txt']), null);
    assert.equal(validateUrl('', []), 'required');
});

await test('валидаторы Phase 2–4 принимают валидные и отклоняют битые значения', () => {
    assert.equal(validateProxy('socks5h://127.0.0.1:1080'), null);
    assert.ok(validateProxy('ftp://127.0.0.1:21'));
    assert.equal(validateHeaders('Authorization: Bearer tok\nX-Test: 1'), null);
    assert.ok(validateHeaders('BrokenHeader'));
    assert.equal(validateSources('https://example.com/a\n/etc/getmygeo/input/b.txt'), null);
    assert.ok(validateSources('not-a-url'));
    assert.equal(validateAttrFilter('@cn\n@-ads'), null);
    assert.ok(validateAttrFilter('bad attr!'));
    assert.equal(validateSplitMode('domain'), null);
    assert.ok(validateSplitMode('both'));
    assert.equal(validateFormatVersion('2'), null);
    assert.ok(validateFormatVersion('9'));

    const res = validateList({
        name: 'adv',
        url: '',
        type: 'domain',
        output_type: 'srs',
        sources: 'https://example.com/a.txt',
        proxy: 'socks5://127.0.0.1:1080',
        headers: 'X-A: 1',
        attr_filter: '@-ads',
        split_mode: 'domain',
        format_version: '2',
    }, ['/etc/sing-box']);
    assert.equal(res.valid, true);
});

await test('splitSources и format-specific validateFormatTarget', () => {
    assert.deepEqual(splitSources(''), { url: '', sources: [] });
    assert.deepEqual(
        splitSources('https://example.com/1.txt\n\n/etc/getmygeo/input/2.txt\n'),
        { url: 'https://example.com/1.txt', sources: ['/etc/getmygeo/input/2.txt'] },
    );

    assert.equal(validateFormatTarget('domain', 'mrs'), null);
    assert.equal(validateFormatTarget('ipcidr', 'mrs'), null);
    assert.ok(validateFormatTarget('classical', 'mrs'));

    assert.equal(validateFormatTarget('classical', 'mihomo'), null);
    assert.ok(validateFormatTarget('bogus', 'mihomo'));

    assert.equal(validateFormatTarget('vpn_list', 'nftables'), null);
    assert.ok(validateFormatTarget('1bad-name', 'nftables'));

    assert.equal(validateFormatTarget('server:127.0.0.1#5353', 'dnsmasq'), null);
    assert.equal(validateFormatTarget('nftset:4#inet#fw#vpn', 'dnsmasq'), null);
    assert.ok(validateFormatTarget('nftset:', 'dnsmasq'));
    assert.ok(validateFormatTarget('address:1.2.3.4/24', 'dnsmasq'));

    const badMrs = validateList({
        name: 'm1',
        url: 'https://example.com/list.txt',
        type: 'domain',
        output_type: 'mrs',
        format_target: 'classical',
    }, ['/usr/share/dae']);
    assert.equal(badMrs.valid, false);
    assert.ok(badMrs.errors.format_target);
});

// ─── итог ────────────────────────────────────────────────────────────

console.log('');
if (failed === 0) {
    console.log(
        'Все тесты пройдены: ' + passed + ' ok, 0 failed.',
    );
} else {
    console.log('Провалено: ' + failed + ' из ' + (passed + failed) + '.');
    for (const { name, err } of failures) {
        console.log('\n--- ' + name);
        console.log(err.stack || String(err));
    }
    process.exit(1);
}