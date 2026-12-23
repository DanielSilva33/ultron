# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# The UI comes from the same tree as the binary; TAGS picks the stage, so a
# build without ui skips node. A host's web/dist never reaches the image.
ARG TAGS=""
FROM scratch AS web
WORKDIR /web/dist

FROM node:24-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS webui
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM web${TAGS} AS dist

FROM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
COPY --from=dist /web/dist web/dist
ARG TAGS=""
ARG VERSION=dev
ARG DIRTY=unknown
ARG BUILT=unknown
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -tags "$TAGS" -ldflags "-s -w -X main.version=$VERSION -X main.dirty=$DIRTY -X main.buildTime=$BUILT" -o /out/ultron ./cmd/ultron

FROM scratch
ARG VERSION=dev
ARG DIRTY=unknown
ARG BUILT=unknown
# `ultron install --brain` names the image by these.
LABEL org.opencontainers.image.revision=$VERSION org.opencontainers.image.created=$BUILT dev.ultron.dirty=$DIRTY
COPY --from=build /out/ultron /ultron
USER 65532:65532
EXPOSE 7730
ENTRYPOINT ["/ultron"]
CMD ["serve"]
