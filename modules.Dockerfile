# Only files: the image of Flui copies /modules from here.
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETARCH
RUN test -n "$TARGETARCH" || { echo "Build this with BuildKit: TARGETARCH is empty." >&2; exit 1; }
RUN ARCHS="$TARGETARCH" scripts/bundle-modules.sh /out && mv "/out/$TARGETARCH" /modules

FROM scratch
LABEL org.opencontainers.image.title="Flui provider modules" \
      org.opencontainers.image.description="The programs Flui uses to talk to cloud providers." \
      org.opencontainers.image.source="https://github.com/flui-cloud/infra" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /modules /modules
USER 65534:65534
