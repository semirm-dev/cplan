FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /cplan ./cmd/cplan

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /cplan /cplan
# cplan listens on :$PORT. Cloud Run sets it; this default is for a plain docker run.
ENV PORT=8080
ENTRYPOINT ["/cplan"]
