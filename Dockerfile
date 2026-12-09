# Builds one static binary (templates, styles and migrations included) and
# ships it on a minimal image.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/aes ./cmd/aes

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/aes /aes
EXPOSE 8080
ENTRYPOINT ["/aes"]
