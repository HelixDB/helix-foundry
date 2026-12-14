# Helix Foundry's site as a self-hosted build (src/shared/deployment.ts), by
# FOUNDRY_MODE, fixed at build:
#   local  one owner on this machine, no sign-in (ghcr.io/helixdb/foundry-site)
#   team   a company's install: sign-in with its own SSO (OIDC), through the
#          API (ghcr.io/helixdb/foundry-site-team)
# It needs, at run time:
#   HELIX_WFE_ORIGIN     the install's API, e.g. http://pod:8081
#   FOUNDRY_ORIGIN       the origin the browser uses: loopback for local, e.g.
#                        http://localhost:3000; the install's https origin for team
#   FOUNDRY_LOCAL_TOKEN  the token the API accepts from the site (local: as
#                        its owner; team: for sign-in only), or
#   FOUNDRY_LOCAL_TOKEN_FILE  a file holding it, read until it has one
#   FOUNDRY_SSO_LABEL    team only: the sign-in button's text
# The hosted site is built by Vercel, not from this file.

FROM node:24-bookworm-slim AS build
WORKDIR /app
RUN corepack enable
COPY package.json pnpm-lock.yaml ./
# The install's postinstall copies pdf.js's assets into public/pdfjs.
COPY scripts/pdfjs-assets.mjs scripts/
RUN pnpm install --frozen-lockfile
COPY . .
ARG FOUNDRY_MODE=local
ENV NEXT_PUBLIC_FOUNDRY_MODE=${FOUNDRY_MODE} NEXT_TELEMETRY_DISABLED=1
RUN case "$NEXT_PUBLIC_FOUNDRY_MODE" in local|team) ;; *) echo "FOUNDRY_MODE must be local or team" >&2; exit 1 ;; esac \
    && pnpm build \
    && cp -r public .next/standalone/ \
    && cp -r .next/static .next/standalone/.next/

FROM node:24-bookworm-slim
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 PORT=3000 HOSTNAME=0.0.0.0
COPY --from=build --chown=node:node /app/.next/standalone ./
USER node
EXPOSE 3000
HEALTHCHECK --interval=10s --timeout=5s CMD ["node", "-e", "fetch('http://127.0.0.1:3000/').then(r => process.exit(r.ok ? 0 : 1), () => process.exit(1))"]
CMD ["node", "server.js"]
