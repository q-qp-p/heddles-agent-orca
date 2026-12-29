# Build the manager binary
FROM --platform=$BUILDPLATFORM golang:1.26 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.sum ./
# A go.mod replace to a local directory needs that directory's go.mod before the download.
# BEGIN generated go-mod-replaces (hack/gen-docker-copies; run `make docker-deps`, do not edit)
COPY third_party/switchyard/bindings/go/go.mod third_party/switchyard/bindings/go/go.mod
COPY third_party/switchyard/bindings/go/go.sum third_party/switchyard/bindings/go/go.sum
# END generated go-mod-replaces
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN go mod download

# Copy the Go source
# BEGIN generated go-deps (hack/gen-docker-copies; run `make docker-deps`, do not edit)
COPY api/v1alpha1/ api/v1alpha1/
COPY cmd/*.go cmd/
COPY internal/acpfs/ internal/acpfs/
COPY internal/agentrefs/ internal/agentrefs/
COPY internal/apiserver/ internal/apiserver/
COPY internal/boardcrypto/ internal/boardcrypto/
COPY internal/boards/ internal/boards/
COPY internal/buildinfo/ internal/buildinfo/
COPY internal/checkpoint/ internal/checkpoint/
COPY internal/compute/ internal/compute/
COPY internal/connections/ internal/connections/
COPY internal/controller/ internal/controller/
COPY internal/dispatch/*.go internal/dispatch/
COPY internal/dispatch/catalogue/ internal/dispatch/catalogue/
COPY internal/dispatch/decision/ internal/dispatch/decision/
COPY internal/dispatch/llmdecider/ internal/dispatch/llmdecider/
COPY internal/dispatch/providerdecider/ internal/dispatch/providerdecider/
COPY internal/egress/ internal/egress/
COPY internal/evals/calibrate/ internal/evals/calibrate/
COPY internal/evals/compare/ internal/evals/compare/
COPY internal/evals/gate/ internal/evals/gate/
COPY internal/evals/graders/ internal/evals/graders/
COPY internal/evals/judge/ internal/evals/judge/
COPY internal/evals/redact/ internal/evals/redact/
COPY internal/evals/runner/ internal/evals/runner/
COPY internal/execution/ internal/execution/
COPY internal/executor/ internal/executor/
COPY internal/framework/ internal/framework/
COPY internal/githubapp/ internal/githubapp/
COPY internal/inbound/ internal/inbound/
COPY internal/mcp/ internal/mcp/
COPY internal/memory/ internal/memory/
COPY internal/netguard/ internal/netguard/
COPY internal/notify/ internal/notify/
COPY internal/oauth/ internal/oauth/
COPY internal/openshell/ internal/openshell/
COPY internal/podbuilder/ internal/podbuilder/
COPY internal/postgresql/ internal/postgresql/
COPY internal/quota/ internal/quota/
COPY internal/rag/*.go internal/rag/
COPY internal/ratelimit/ internal/ratelimit/
COPY internal/redact/ internal/redact/
COPY internal/router/ internal/router/
COPY internal/routingbench/ internal/routingbench/
COPY internal/runoutput/ internal/runoutput/
COPY internal/schedule/ internal/schedule/
COPY internal/security/ internal/security/
COPY internal/shellsandbox/ internal/shellsandbox/
COPY internal/state/ internal/state/
COPY internal/tenancy/ internal/tenancy/
COPY internal/webhook/ internal/webhook/
COPY third_party/switchyard/bindings/go/ third_party/switchyard/bindings/go/
# END generated go-deps

ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a \
    -ldflags "-s -w -X github.com/heddles/agent-orca/internal/buildinfo.Version=${VERSION}" \
    -o bin/manager cmd/main.go

# Use distroless as minimal base image to package the manager binary
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=builder /workspace/bin/manager .
USER 65532:65532

ENTRYPOINT ["/manager"]
