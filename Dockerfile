FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /cplan ./cmd/cplan

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /cplan /cplan
# Cloud Run sends traffic to $PORT, which is 8080 unless the service overrides it.
ENTRYPOINT ["/cplan", "-addr", ":8080"]
