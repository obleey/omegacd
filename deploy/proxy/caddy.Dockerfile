# omegacd-caddy (Q406, Q572): Caddy with caddy-dns/cloudflare, the Caddy of proxy/caddy.yaml in every OMEGACD_TLS mode;
# built by each release for amd64 and arm64 with the fixes since Caddy's own image, its digest in the release's
# SHA256SUMS and in its install.sh. Other DNS providers on request. Its bases by digest (E5).
FROM caddy:2.11-builder@sha256:409a9e515de42fb07fda78ac23b0c37f75d6a039858c399cad3de5c1c97eeeeb AS build
# and two of Caddy's modules past the fixes its release lacks (Q572); Renovate keeps each version
RUN xcaddy build --with github.com/caddy-dns/cloudflare@v0.2.4 \
    --replace github.com/klauspost/compress=github.com/klauspost/compress@v1.20.2 \
    --replace golang.org/x/net=golang.org/x/net@v0.65.0

FROM caddy:2.11@sha256:ba5419d52b77fc3e52d78418342ed27f009d9d36dbae790d12a5dfbbde1b4ab7
# Alpine's fixes since the base was built: each release's image has them (Q572)
RUN apk upgrade --no-cache
COPY --from=build /usr/bin/caddy /usr/bin/caddy
