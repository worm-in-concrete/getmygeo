// webpack.config.js
//
// Собирает LuCI-модуль в промежуточный бандл .tmp/luci-bundle.js.
// Финальную LuCI-форму файл получает в scripts/wrap-luci.js:
// 'require rpc'; 'require baseclass'; в начале и return в конце.
//
// Webpack нативно такую форму выдать не может. Все его форматы
// вывода (umd, amd, commonjs2, var, module) оборачивают результат
// в конструкцию, которую LuCI-загрузчик не парсит: он ищет
// 'require' регулярками в первых строках и берёт результат return
// из последнего оператора. Поэтому здесь — обычная библиотечная
// сборка, а LuCI-специфика — отдельным шагом.

import path from 'node:path';
import { fileURLToPath } from 'node:url';
import webpack from 'webpack';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

export default (env, argv) => {
    const isProd = argv.mode === 'production';

    return {
        mode: isProd ? 'production' : 'development',

        // Браузер без Node-полифилов: ядро не использует ни
        // process, ни Buffer, ни require.
        target: ['web', 'es2020'],
        node: false,

        entry: path.resolve(__dirname, 'src', 'luci', 'api.src.js'),

        output: {
            path: path.resolve(__dirname, '.tmp'),
            filename: 'luci-bundle.js',

            // Создаёт в файле переменную:
            //     var __luciFactory__ = (() => { ... })();
            // export: 'default' берёт default-экспорт entry-модуля,
            // то есть функцию make(rpc, baseclass).
            // wrap-luci.js читает эту переменную в футере.
            library: {
                name: '__luciFactory__',
                type: 'var',
                export: 'default',
            },

            // IIFE-обёртка изолирует модули ядра друг от друга,
            // но при этом весь бандл остаётся одним выражением
            // на верхнем уровне — удобно для дочитывания
            // пост-скриптом.
            iife: true,

            // Старую .tmp/у вычищаем, чтобы не смешивать артефакты
            // разных сборок.
            clean: true,
        },

        // Source map ломает требование «последний оператор — return».
        // Даже если wrap-luci.js его срежет, нет смысла генерировать
        // то, что сразу выбрасывается.
        devtool: false,

        optimization: {
            minimize: isProd,

            // Один вход — один выход. Никаких динамических import(),
            // никаких чанков: LuCI исполняет файл через new Function
            // и подгрузить второй файл не сможет.
            runtimeChunk: false,
            splitChunks: false,
            concatenateModules: true,

            // Имена экспортов не переименовывать: __luciFactory__
            // на верхнем уровне — это переменная, к которой
            // обращается футер. Она не часть module.exports и
            // должна сохраниться под своим именем.
            mangleExports: false,
        },

        plugins: [
            // Страховка от случайного import() в ядре: если он
            // появится, сборка должна упасть, а не выдать
            // многомодульный бандл, который LuCI не загрузит.
            new webpack.optimize.LimitChunkCountPlugin({
                maxChunks: 1,
            }),
        ],

        stats: {
            colors: true,
            modules: false,
            children: false,
        },
    };
};