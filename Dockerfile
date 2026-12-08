FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH VERSION=dev COMMIT=none
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X github.com/ondrejsikax/metrics-generator/cmd.version=$VERSION -X github.com/ondrejsikax/metrics-generator/cmd.commit=$COMMIT" \
    -o /out/metrics-generator .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/metrics-generator /metrics-generator
EXPOSE 8000
ENTRYPOINT ["/metrics-generator"]
