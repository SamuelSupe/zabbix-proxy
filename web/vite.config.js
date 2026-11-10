import {defineConfig} from 'vite';
export default defineConfig({base:'/console/',build:{outDir:'../internal/webui/dist',emptyOutDir:true,assetsDir:'assets',sourcemap:false}});
