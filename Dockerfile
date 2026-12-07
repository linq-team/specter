FROM --platform=$BUILDPLATFORM golang:1.27.4@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /specter ./cmd/specter

# Fake Logpush sender for `docker compose`; never published.
FROM build AS sender-build
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /send-sample ./scripts/send-sample

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS sender
COPY --from=sender-build /send-sample /send-sample
ENTRYPOINT ["/send-sample"]

# The default (last) target is the published image.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/linq-team/specter" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.description="Live map of HTTP traffic arcs from clients through edge locations to your origin"
COPY --from=build /specter /specter
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/specter"]
