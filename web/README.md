# Center product UI

Vite + React + TypeScript SPA hosted same-origin by `zeroloop-center`.

## Scripts

| Command | Purpose |
|---|---|
| `npm run dev` | Vite dev server (proxies `/auth` and `/v1` to local Center) |
| `npm run build` | Production build into `web/dist` |
| `npm run build:center` | Build and copy into `internal/center/ui/dist` for embed |
| `npm test` | Smoke tests |

Center serves the embedded UI by default. Override with `-web-dir path/to/dist` during local iteration.

Chat polls the selected Agent every two seconds. `GET /v1/workspaces/{ws}/agents/{agent}/messages?after=latest`
returns the last 1000 messages at most. Subsequent requests use `after=<next>` for the next
page in transcript order. `received_through` acknowledges pending workspace sequences even
on empty pages. Omitting the query still returns the original message array.

## LAN development with hot reload

Run the Vite server on the same hostname or LAN IP as Center so the HTTPS
login cookie is available on both ports. Use a certificate valid for that
hostname and the CA that issued Center's certificate.

```sh
export ZEROLOOP_DEV_CENTER=https://CENTER_HOST:CENTER_PORT
export ZEROLOOP_DEV_ORIGIN=https://CENTER_HOST:5175
export ZEROLOOP_DEV_CERT=/path/to/web-cert.pem
export ZEROLOOP_DEV_KEY=/path/to/web-key.pem
export NODE_EXTRA_CA_CERTS=/path/to/center-ca.pem
npm run dev -- --host CENTER_HOST --port 5175 --strictPort
```

Sign in at the Center URL, which receives the OIDC callback, then open the
Vite URL. The running Center and Worker supply chat and tool-call history.
