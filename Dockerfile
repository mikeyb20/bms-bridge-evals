# Eval lab image: every eval-side component in one static binary.
#   docker run ghcr.io/mikeyb20/bms-bridge-evals:<tag> <component>
# Components: ahu-sim, elevator-sim, faultbox, webhook-tap, faultctl.
FROM golang:1.24-alpine AS build
ARG VERSION=dev
WORKDIR /src/lab
COPY lab/go.mod lab/go.sum ./
RUN go mod download
COPY lab/ ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/evalkit ./cmd/evalkit

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/evalkit /evalkit
EXPOSE 8080 502 1502
ENTRYPOINT ["/evalkit"]
CMD ["ahu-sim"]
