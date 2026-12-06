FROM node:24-bookworm-slim@sha256:f3690d9da7fcdea20facb2f14f08cbd0f6e442164d8b4bae44f11e850597b48f

RUN apt-get update \
    && apt-get install -y --no-install-recommends bash ca-certificates curl fd-find git postgresql-client ripgrep \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && rm -rf /var/lib/apt/lists/* \
    && npm install -g @anthropic-ai/claude-code@2.1.114 \
    && install -d -o node -g node /workspace

USER node
WORKDIR /workspace
ENV HOME=/tmp \
    CLAUDE_CONFIG_DIR=/tmp/claude \
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
