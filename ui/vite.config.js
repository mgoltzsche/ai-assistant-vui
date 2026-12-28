import {defineConfig} from 'vite';
import { viteStaticCopy } from 'vite-plugin-static-copy'

export default defineConfig({
  build: {
    target: 'esnext'
  },
  plugins: [
    viteStaticCopy({
      targets: [
        {
          src: 'node_modules/@ricky0123/vad-web/dist/vad.worklet.bundle.min.js',
          dest: './',
          rename: { stripBase: true }
        },
        {
          src: 'node_modules/@ricky0123/vad-web/dist/silero_vad_v6.onnx',
          dest: './',
          rename: { stripBase: true }
        },
        {
          src: 'node_modules/openwakeword-web/src/mic-worklet.js',
          dest: './',
          rename: { stripBase: true }
        },
        {
          src: 'node_modules/onnxruntime-web/dist/ort-wasm-simd-threaded*.mjs',
          dest: './',
          rename: { stripBase: true }
        },
        {
          src: 'node_modules/onnxruntime-web/dist/*.wasm',
          dest: './',
          rename: { stripBase: true }
        }
      ]
    })],
})
