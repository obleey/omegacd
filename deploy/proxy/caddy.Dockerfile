# omegacd-caddy (Q406): Caddy with caddy-dns/cloudflare, for OMEGACD_TLS=cloudflare-dns only (proxy/caddy-cloudflare-dns.yaml);
# built by each release for amd64 and arm64, its digest in the release's SHA256SUMS and in its install.sh. Other DNS
# providers on request. Its bases by digest (E5).
FROM caddy:2.10-builder@sha256:01668408cc26e2e00c9d067c30cb43b2ba14ad1f2808beda55503cb2a31f59dc AS build
RUN xcaddy build --with github.com/caddy-dns/cloudflare@v0.2.4

FROM caddy:2.10@sha256:c3d7ee5d2b11f9dc54f947f68a734c84e9c9666c92c88a7f30b9cba5da182adb
COPY --from=build /usr/bin/caddy /usr/bin/caddy
