# Center product UI

Vite + React + TypeScript SPA hosted same-origin by `zeroloop-center`.

## Scripts

| Command | Purpose |
|---|---|
| `npm run dev` | Vite dev server (proxies `/auth` and `/v1` to local Center) |
| `npm run build` | Production build into `web/dist` |
| `npm run build:center` | Build and copy into `cmd/zeroloop-center/ui/dist` for embed |
| `npm test` | Smoke tests |

Center serves the embedded UI by default. Override with `-web-dir path/to/dist` during local iteration.
