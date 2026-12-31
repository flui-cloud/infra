# Built from the root of the repository:
#   docker buildx build -f certificate-webhook/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY certificate-webhook/go.mod certificate-webhook/go.sum certificate-webhook/
RUN go mod download && cd certificate-webhook && go mod download
COPY . .
ARG TARGETARCH
RUN test -n "$TARGETARCH" || { echo "Build this with BuildKit: TARGETARCH is empty." >&2; exit 1; }
RUN PROVIDERS="$(tr '\n' ' ' < certificate-webhook/providers)" ARCHS="$TARGETARCH" \
    scripts/bundle-modules.sh /out && mv "/out/$TARGETARCH" /modules
RUN scripts/licences.sh certificate-webhook . > /THIRD_PARTY_LICENCES
RUN cd certificate-webhook && CGO_ENABLED=0 GOOS=linux GOARCH="$TARGETARCH" \
    go build -trimpath -ldflags="-s -w -buildid=" -o /certificate-webhook .

FROM scratch
LABEL org.opencontainers.image.title="Flui certificate webhook" \
      org.opencontainers.image.description="Answers the DNS challenges of cert-manager with Flui's provider modules." \
      org.opencontainers.image.source="https://github.com/flui-cloud/infra" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /modules /modules
COPY --from=build /THIRD_PARTY_LICENCES /THIRD_PARTY_LICENCES
COPY --from=build /certificate-webhook /certificate-webhook
USER 65534:65534
ENTRYPOINT ["/certificate-webhook"]
