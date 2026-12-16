FROM node:24-bookworm-slim@sha256:f3690d9da7fcdea20facb2f14f08cbd0f6e442164d8b4bae44f11e850597b48f

ARG CLAUDE_CODE_VERSION=2.1.345
ARG GH_VERSION=2.107.0

RUN apt-get update \
    && apt-get install -y --no-install-recommends bash ca-certificates curl fd-find git jq postgresql-client procps ripgrep \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && arch="$(dpkg --print-architecture)" \
    && curl -fsSL -o /tmp/gh.deb "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.deb" \
    && curl -fsSL -o /tmp/gh.sums "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_checksums.txt" \
    && echo "$(grep " gh_${GH_VERSION}_linux_${arch}.deb$" /tmp/gh.sums | cut -d" " -f1)  /tmp/gh.deb" | sha256sum -c - \
    && dpkg -i /tmp/gh.deb && rm -f /tmp/gh.deb /tmp/gh.sums \
    && rm -rf /var/lib/apt/lists/* \
    && npm install -g "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
    && install -d -o node -g node /workspace

# git and gh read GITHUB_TOKEN, an OpenShell placeholder. The sandbox proxy
# swaps it for the real token on github.com only; the agent never sees it.
RUN git config --system credential.https://github.com.helper \
      '!f() { test "$1" = get && echo username=x-access-token && echo "password=${GITHUB_TOKEN}"; }; f' \
    && git config --system init.defaultBranch main

USER node
WORKDIR /workspace
ENV HOME=/tmp \
    CLAUDE_CONFIG_DIR=/tmp/claude \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
