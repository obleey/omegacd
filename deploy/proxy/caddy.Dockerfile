# omegacd-caddy (Q406): Caddy with caddy-dns/cloudflare, for OMEGACD_TLS=cloudflare-dns only (proxy/caddy-cloudflare-dns.yaml);
# built by each release for amd64 and arm64, its digest in the release's SHA256SUMS and in its install.sh. Other DNS
# providers on request.
ARG CADDY=2.10
FROM caddy:${CADDY}-builder AS build
RUN xcaddy build --with github.com/caddy-dns/cloudflare@v0.2.4

FROM caddy:${CADDY}
COPY --from=build /usr/bin/caddy /usr/bin/caddy
