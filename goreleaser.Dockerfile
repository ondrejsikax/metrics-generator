# Used by goreleaser, which builds the binaries itself. For a local build use Dockerfile.
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/metrics-generator /metrics-generator
EXPOSE 8000
ENTRYPOINT ["/metrics-generator"]
