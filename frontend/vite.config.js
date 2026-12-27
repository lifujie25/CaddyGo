import { defineConfig } from 'vite';
import { copyFileSync } from 'node:fs';

export default defineConfig({
  plugins: [{
    name: 'upstream-license',
    closeBundle() {
      copyFileSync('node_modules/@thegw/liquidglass-vue/LICENSE.upstream', '../public/liquid-glass/LICENSE.upstream.txt');
    },
  }],
  build: {
    outDir: '../public/liquid-glass',
    emptyOutDir: true,
    modulePreload: false,
    license: { fileName: 'licenses.txt' },
    rollupOptions: {
      input: 'glass.js',
      output: { entryFileNames: 'glass.js', inlineDynamicImports: true },
    },
  },
});
