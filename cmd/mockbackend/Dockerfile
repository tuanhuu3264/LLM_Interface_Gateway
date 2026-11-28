# Build context is the repository root:
#   docker build -f cmd/mockbackend/Dockerfile -t llm-mockbackend:dev .
FROM golang:1.26@sha256:6e59e17a20f13c102e49d82dffab66d41cffe6c266b225d82794328aea859ab5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mockbackend ./cmd/mockbackend

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/mockbackend /mockbackend
USER nonroot:nonroot
EXPOSE 9001 9101
ENTRYPOINT ["/mockbackend"]
