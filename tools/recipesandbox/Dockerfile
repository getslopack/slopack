# The image in which verify runs recipe runtimes: the compilers and
# libraries native packages and Ruby builds need, and mise. slopack pins the
# digest that .github/workflows/recipe-sandbox.yml publishes.
FROM buildpack-deps:trixie@sha256:53cc146418fe93a530d1e2dc2deac5ed5b075e3612d5e17ab3b5f6bfaade48fb

ARG TARGETARCH
ARG MISE_VERSION=v2026.12.9
ARG MISE_SHA256_AMD64=36e459756b4bbd30597f8218d87accd675a1ce41fc3494d9e7bb751966cf0d03
ARG MISE_SHA256_ARM64=fac352988badfe4f15f86e7e1e8667918200a459e1b4720b106fecbebc0eff51

RUN apt-get update \
	&& apt-get install -y --no-install-recommends python3 python3-venv \
	&& rm -rf /var/lib/apt/lists/*

RUN set -eu; \
	case "$TARGETARCH" in \
		amd64) asset=linux-x64; sum="$MISE_SHA256_AMD64" ;; \
		arm64) asset=linux-arm64; sum="$MISE_SHA256_ARM64" ;; \
		*) echo "unsupported architecture $TARGETARCH" >&2; exit 1 ;; \
	esac; \
	curl -fsSL -o /usr/local/bin/mise "https://github.com/jdx/mise/releases/download/$MISE_VERSION/mise-$MISE_VERSION-$asset"; \
	echo "$sum  /usr/local/bin/mise" | sha256sum -c -; \
	chmod 0755 /usr/local/bin/mise; \
	mise --version

ENV MISE_YES=1
CMD ["sleep", "infinity"]
