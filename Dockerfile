# ---- build stage ----
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN go mod tidy && CGO_ENABLED=0 go build -ldflags="-s -w" -o /selfhost-ui .

# ---- runtime stage ----
FROM alpine:3.20
COPY --from=build /selfhost-ui /usr/local/bin/selfhost-ui
WORKDIR /app
COPY static/ /app/static
ENV DB_PATH=/data/services.db
EXPOSE 8080
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:8080/api/services >/dev/null 2>&1 || exit 1
CMD ["selfhost-ui"]
