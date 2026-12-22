FROM node:24-bookworm-slim@sha256:f3690d9da7fcdea20facb2f14f08cbd0f6e442164d8b4bae44f11e850597b48f

ARG CLAUDE_CODE_VERSION=2.1.345
ARG GH_VERSION=2.107.0
ARG GO_VERSION=1.27.5
ARG GO_SHA256_AMD64=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
ARG GO_SHA256_ARM64=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb

RUN apt-get update \
    && apt-get install -y --no-install-recommends bash ca-certificates curl fd-find git jq postgresql-client procps python3 python3-pip python3-venv ripgrep \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && arch="$(dpkg --print-architecture)" \
    && curl -fsSL -o /tmp/gh.deb "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.deb" \
    && curl -fsSL -o /tmp/gh.sums "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_checksums.txt" \
    && echo "$(grep " gh_${GH_VERSION}_linux_${arch}.deb$" /tmp/gh.sums | cut -d" " -f1)  /tmp/gh.deb" | sha256sum -c - \
    && dpkg -i /tmp/gh.deb && rm -f /tmp/gh.deb /tmp/gh.sums \
    && go_sha="$(if [ "$arch" = arm64 ]; then echo "$GO_SHA256_ARM64"; else echo "$GO_SHA256_AMD64"; fi)" \
    && curl -fsSL -o /tmp/go.tgz "https://go.dev/dl/go${GO_VERSION}.linux-${arch}.tar.gz" \
    && echo "${go_sha}  /tmp/go.tgz" | sha256sum -c - \
    && tar -C /usr/local -xzf /tmp/go.tgz && rm -f /tmp/go.tgz \
    && ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/ \
    && rm -rf /var/lib/apt/lists/* \
    && npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
    && install -d -o node -g node /workspace

# Settings live in files, not ENV: OpenShell exec sessions do not get the
# image ENV. The policy allows only this go binary, so GOTOOLCHAIN=local.
# pip installs with --user, as /usr is read-only in the sandbox.
#
# git and gh read GITHUB_TOKEN, an OpenShell placeholder. The sandbox proxy
# swaps it for the real token on github.com only; the agent never sees it.
RUN git config --system credential.https://github.com.helper \
      '!f() { test "$1" = get && echo username=x-access-token && echo "password=${GITHUB_TOKEN}"; }; f' \
    && git config --system init.defaultBranch main \
    && sed -i 's/^GOTOOLCHAIN=.*/GOTOOLCHAIN=local/' /usr/local/go/go.env \
    && printf '[global]\nbreak-system-packages = true\n' > /etc/pip.conf

USER node
WORKDIR /workspace
ENV HOME=/tmp \
    CLAUDE_CONFIG_DIR=/tmp/claude \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
