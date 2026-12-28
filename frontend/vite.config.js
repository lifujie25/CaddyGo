import { defineConfig } from 'vite';
import { copyFileSync } from 'node:fs';

const outDir = '../internal/caddygo/public/liquid-glass';

export default defineConfig({
  plugins: [{
    name: 'upstream-license',
    closeBundle() {
      copyFileSync('node_modules/@thegw/liquidglass-vue/LICENSE.upstream', `${outDir}/LICENSE.upstream.txt`);
    },
  }],
  build: {
    outDir,
    emptyOutDir: true,
    modulePreload: false,
    license: { fileName: 'licenses.txt' },
    rollupOptions: {
      input: 'glass.js',
      output: { entryFileNames: 'glass.js', inlineDynamicImports: true },
    },
  },
});
