# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -mod=readonly -trimpath -o /out/tinyappyard .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates \
    && addgroup -S -g 10001 yard \
    && adduser -S -D -H -u 10001 -G yard yard \
    && install -d -o yard -g yard -m 0700 /data
COPY --from=build /out/tinyappyard /usr/local/bin/tinyappyard
USER yard
ENV TINYAPPYARD_DATA_DIR=/data
EXPOSE 8090
ENTRYPOINT ["/usr/local/bin/tinyappyard"]
CMD ["serve", "--http=0.0.0.0:8090"]
