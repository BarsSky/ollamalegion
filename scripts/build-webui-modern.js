#!/usr/bin/env node
/**
 * build-webui-modern.js — R909: собрать новый WebUI-рантайм (Preact + TanStack Query).
 *
 * ЗАЧЕМ. Docker-образ WebUI остаётся offline: он копирует готовые файлы
 * `webui/js` и не запускает npm/esbuild при сборке. Поэтому исходники нового
 * рантайма лежат в `webui/src/modern`, а этот скрипт собирает один
 * самодостаточный classic-IIFE бандл в `webui/js/modules/modern-ui.js`.
 * Бандл коммитится вместе с исходниками; Docker и `webui/static` его не
 * собирают.
 *
 * ЗАПУСК:
 *   npm run build:webui
 *
 * Зависимости — только devDependencies корневого package.json; они не попадают
 * в runtime-образ.
 */
'use strict';

const path = require('path');
const esbuild = require('esbuild');

const ROOT = path.join(__dirname, '..');
const ENTRY = path.join(ROOT, 'webui', 'src', 'modern', 'index.jsx');
const OUTFILE = path.join(ROOT, 'webui', 'js', 'modules', 'modern-ui.js');

async function main() {
    const result = await esbuild.build({
        entryPoints: [ENTRY],
        outfile: OUTFILE,
        bundle: true,
        format: 'iife',
        platform: 'browser',
        target: ['es2020'],
        jsx: 'automatic',
        jsxImportSource: 'preact',
        minify: true,
        legalComments: 'none',
        define: {
            'process.env.NODE_ENV': '"production"',
        },
        banner: {
            js: '/* R909 modern WebUI runtime: Preact (MIT) + TanStack Query (MIT). See webui/js/vendor/preact-query-LICENSES.txt. Built by scripts/build-webui-modern.js. */',
        },
        logLevel: 'info',
    });
    if (result.errors && result.errors.length) {
        process.exitCode = 1;
    }
    console.log('[build-webui-modern] wrote ' + path.relative(ROOT, OUTFILE));
}

main().catch((err) => {
    console.error(err);
    process.exit(1);
});
