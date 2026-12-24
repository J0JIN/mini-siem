FROM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/ ./cmd/api ./cmd/generator

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/api /api
# README의 빠른 시작에서 docker compose exec api generator로 실행한다.
COPY --from=build /out/generator /usr/local/bin/generator
EXPOSE 8080
ENTRYPOINT ["/api"]
