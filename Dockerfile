# Build stages run natively on the build machine and cross-compile for the target platform.
FROM --platform=$BUILDPLATFORM node:26-alpine AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml ./
# Node 26 ships no corepack: install the pnpm package.json's packageManager pins (Q226)
RUN npm install -g "$(node -p 'require("./package.json").packageManager')" && pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS go
ARG VERSION=""
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/build ./web/build
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/obleey/omegacd/internal/version.Version=${VERSION}" \
    -o /omegacd ./cmd/omegacd

FROM alpine:3.25
ARG VERSION=""
LABEL org.opencontainers.image.title="OmegaCD" \
      org.opencontainers.image.description="GitOps continuous delivery for Docker Compose" \
      org.opencontainers.image.source="https://github.com/obleey/omegacd" \
      org.opencontainers.image.url="https://github.com/obleey/omegacd" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}"
# Git over SSH goes through go-git: no ssh binary (Q106). Never root (Q236): its folders are the omegacd user's, so a new
# named volume mounted on one is too; the Agent's container joins the engine socket's group (deploy/compose.agent.yaml)
RUN apk add --no-cache ca-certificates && \
    addgroup -S -g 10001 omegacd && adduser -S -D -H -u 10001 -G omegacd -h /data omegacd && \
    mkdir -p /data /etc/omegacd/source-tls /var/lib/omegacd-agent && \
    chown omegacd:omegacd /data /etc/omegacd /etc/omegacd/source-tls /var/lib/omegacd-agent
# tests swap this stage for a binary of their own: docker buildx build --build-context go=DIR
COPY --from=go /omegacd /usr/local/bin/omegacd
USER omegacd
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["omegacd"]
