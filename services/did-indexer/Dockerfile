FROM golang:1.25-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go schema.sql ./
RUN CGO_ENABLED=0 go build -trimpath -o /did-indexer .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /did-indexer /usr/local/bin/did-indexer

USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/did-indexer"]
