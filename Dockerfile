FROM golang:1.26-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY} CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY migrations ./migrations
COPY pkg ./pkg
RUN go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/lawquery ./cmd/lawqueryctl

FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/ /usr/local/bin/
USER 10001:10001
ENV GIN_MODE=release
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/lawquery"]
