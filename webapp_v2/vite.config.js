import { defineConfig, loadEnv, searchForWorkspaceRoot } from 'vite';
import react from '@vitejs/plugin-react';
import fs from 'fs';
import path from 'path';

// Static assets the React shell shares with the ClojureScript app. They are
// not built by shadow-cljs: /images, /icons and /rdpclient (the RDP bitmap
// decoder the session replay loads) are committed under
// webapp/resources/public, and /data/connections-metadata.json is downloaded
// there by `npm --prefix ../webapp run download-connection-metadata`. Serving
// them from disk means `npm run dev` works without shadow-cljs (the control
// plane never loads the CLJS bundle); only /js and /css still go to :8280.
const CLJS_PUBLIC_DIR = path.resolve(__dirname, '../webapp/resources/public');
// The sidecar listener schema, generated from the daemon's struct tags.
const SIDECAR_SCHEMA = path.resolve(__dirname, '../sidecar/daemon/schema.json');
// The guardrail catalog the sidecar, the TUI and the control plane also read.
const GUARDRAIL_TEMPLATES = path.resolve(__dirname, '../sidecar/guardrails/templates.json');
// The data masking catalog the sidecar, the TUI and the control plane also read.
const MASKING_TEMPLATES = path.resolve(__dirname, '../sidecar/masking/templates.json');
const CLJS_STATIC_PREFIXES = ['/images/', '/icons/', '/data/', '/rdpclient/'];
const CONTENT_TYPES = {
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.gif': 'image/gif',
  '.webp': 'image/webp',
  '.ico': 'image/x-icon',
  '.json': 'application/json',
  '.js': 'text/javascript',
  '.wasm': 'application/wasm',
};
const METADATA_HINT =
  'connections-metadata.json is not downloaded yet. Run: npm --prefix ../webapp run download-connection-metadata';

function cljsStaticAssets() {
  return {
    name: 'hoop-cljs-static-assets',
    // configureServer middlewares run before Vite's internal ones, the proxy
    // included, so a hit here never reaches :8280.
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const pathname = (req.url || '').split('?')[0];
        if (!CLJS_STATIC_PREFIXES.some((prefix) => pathname.startsWith(prefix))) return next();

        let decoded;
        try {
          decoded = decodeURIComponent(pathname);
        } catch {
          res.statusCode = 400;
          res.setHeader('Content-Type', 'text/plain');
          res.end(`Malformed path: ${pathname}`);
          return;
        }
        const relative = path.normalize(decoded).replace(/^([/\\])+/, '');
        const file = path.join(CLJS_PUBLIC_DIR, relative);
        if (!file.startsWith(CLJS_PUBLIC_DIR + path.sep) || !fs.existsSync(file) || !fs.statSync(file).isFile()) {
          res.statusCode = 404;
          res.setHeader('Content-Type', 'text/plain');
          res.end(pathname === '/data/connections-metadata.json' ? METADATA_HINT : `Not found: ${pathname}`);
          return;
        }

        res.setHeader('Content-Type', CONTENT_TYPES[path.extname(file).toLowerCase()] || 'application/octet-stream');
        fs.createReadStream(file).pipe(res);
      });
    },
  };
}

// Same DSNs as the CLJS builds in webapp/shadow-cljs.edn: dev for `vite`,
// release for `vite build`. SENTRY_DSN overrides both.
const SENTRY_DSN = {
  serve: 'https://38e03773be6b0d77219d6678a90ed6a5@o4504559799566336.ingest.us.sentry.io/4508377639092224',
  build: 'https://b2bf390e5cd94bfc83c0005312d796fd@o919346.ingest.sentry.io/6707471',
};

// .env files, overridden by exported variables.
export default defineConfig(({ command, mode }) => {
  const env = loadEnv(mode, __dirname, '');
  return {
    define: {
      __BUILD_ID__: JSON.stringify(Date.now().toString()),
      __SEGMENT_WRITE_KEY__: JSON.stringify(env.SEGMENT_WRITE_KEY || '043Lv52mAcoGOHWVq7n3bxZAVvocyqx0'),
      __SENTRY_DSN__: JSON.stringify(env.SENTRY_DSN || SENTRY_DSN[command]),
      __SENTRY_SAMPLE_RATE__: JSON.stringify(env.SENTRY_SAMPLE_RATE || '1.0')
    },
    plugins: [react(), cljsStaticAssets()],
    resolve: {
      alias: {
        '@': path.resolve(__dirname, './src'),
        '@sidecar-schema': SIDECAR_SCHEMA,
        '@guardrail-templates': GUARDRAIL_TEMPLATES,
        '@masking-templates': MASKING_TEMPLATES
      }
    },
    build: {
      outDir: 'dist',
      sourcemap: false,
      emptyOutDir: true
    },
    server: {
      fs: {
        allow: [searchForWorkspaceRoot(process.cwd()), SIDECAR_SCHEMA, GUARDRAIL_TEMPLATES, MASKING_TEMPLATES]
      },
      proxy: {
        // API requests → gateway backend.
        // Reads API_URL from .env — same variable the CLJS build uses via shadow-cljs closure-defines.
        '/api': {
          target: env.API_URL || 'http://localhost:8009',
          changeOrigin: true
        },
        // ClojureScript build output (JS bundle, CSS) → shadow-cljs dev server.
        // /images, /icons, /data and /rdpclient are served from disk by
        // cljsStaticAssets().
        '/js': {
          target: env.VITE_CLJS_URL || 'http://localhost:8280',
          changeOrigin: true
        },
        '/css': {
          target: env.VITE_CLJS_URL || 'http://localhost:8280',
          changeOrigin: true
        }
      }
    }
  };
});
