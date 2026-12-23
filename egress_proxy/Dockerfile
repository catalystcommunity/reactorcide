# The Reactorcide egress proxy image. Build from this directory:
#   docker buildx build -t <registry>/reactorcide/egress:<tag> egress_proxy
# It needs BuildKit (docker buildx or buildctl).
# It holds two programs:
#   /usr/local/bin/reactorcide-egress      the proxy (Rust), the entrypoint
#   /usr/local/bin/reactorcide-egress-net  the job network helper (Go): the
#       Kubernetes init container and sidecar, and the Docker and containerd
#       helper container. The worker sets the command for it.
# No WASM plugins are in the image. An operator mounts plugin files and
# grants them in the policy.
#
# Each base image has an exact version and the digest of its multi-platform
# index, so a rebuild of the same source uses the same bases. To update a
# base, change the tag and the digest together. Get the digest from the
# Docker-Content-Digest header of the registry manifest request.

#
# The compilers run on the platform of the builder and make code for the
# target platform. An emulated release build of wasmtime takes hours.

FROM --platform=$BUILDPLATFORM rust:1.98.1-bookworm@sha256:93ce27a88655056a51dbdd8f5f2d7ddc071c7b0070fb288a37b5a285fc83971e AS proxy
ARG BUILDARCH
ARG TARGETARCH
WORKDIR /src
# The Rust target, and the C compiler and linker when it is not the platform
# of the builder. /cross.env has the settings for the cargo commands.
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) target=x86_64-unknown-linux-gnu; gcc=x86_64-linux-gnu ;; \
      arm64) target=aarch64-unknown-linux-gnu; gcc=aarch64-linux-gnu ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    echo "export CARGO_BUILD_TARGET=$target" > /cross.env; \
    if [ "$TARGETARCH" != "$BUILDARCH" ]; then \
      rustup target add "$target"; \
      apt-get update; \
      apt-get install -y --no-install-recommends "gcc-$(echo "$gcc" | tr _ -)" "libc6-dev-$TARGETARCH-cross"; \
      rm -rf /var/lib/apt/lists/*; \
      name="$(echo "$target" | tr a-z- A-Z_)"; \
      echo "export CARGO_TARGET_${name}_LINKER=$gcc-gcc CC_$(echo "$target" | tr - _)=$gcc-gcc" >> /cross.env; \
    fi
COPY Cargo.toml Cargo.lock ./
COPY wit ./wit
# Cache the dependencies in a separate layer.
RUN mkdir src && echo 'fn main() {}' > src/main.rs && touch src/lib.rs \
 && . /cross.env && cargo build --release --locked --bin reactorcide-egress && rm -rf src
COPY src ./src
RUN touch src/main.rs src/lib.rs && . /cross.env \
 && cargo build --release --locked --bin reactorcide-egress \
 && install -D "target/$CARGO_BUILD_TARGET/release/reactorcide-egress" /out/reactorcide-egress

FROM --platform=$BUILDPLATFORM golang:1.26.11-bookworm@sha256:dc40a13b61304647ed7e5d581d246b86413dfc29d63c6d018310feb93cd98fc0 AS net
ARG TARGETARCH
WORKDIR /src
COPY netd/go.mod netd/go.sum ./
RUN go mod download
COPY netd ./
RUN CGO_ENABLED=0 GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/reactorcide-egress-net ./cmd/reactorcide-egress-net

FROM gcr.io/distroless/cc-debian12:nonroot@sha256:9dac0a79194e45a7da0158a9c6da57b217585af0786db3845d1f0ec1a0dd182f
COPY --from=proxy /out/reactorcide-egress /usr/local/bin/reactorcide-egress
COPY --from=net /out/reactorcide-egress-net /usr/local/bin/reactorcide-egress-net
USER 65532:65532
ENV REACTORCIDE_EGRESS_LISTEN=:8080 REACTORCIDE_EGRESS_PROXY_LISTEN=:3128
EXPOSE 8080 3128
ENTRYPOINT ["/usr/local/bin/reactorcide-egress"]
