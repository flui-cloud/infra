# Only files: the image of Flui copies /modules from here.
FROM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETARCH
RUN test -n "$TARGETARCH" || { echo "Build this with BuildKit: TARGETARCH is empty." >&2; exit 1; }
RUN scripts/bundle-modules.sh /out && mv "/out/$TARGETARCH" /modules

FROM scratch
COPY --from=build /modules /modules
USER 65534:65534
