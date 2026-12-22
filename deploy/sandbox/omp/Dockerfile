FROM oven/bun:1-debian@sha256:3dddea58e1f8f2240eca906b023fedb944f9a8352515a35309fd0c879fe00aaa

RUN apt-get update \
    && apt-get install -y --no-install-recommends bash ca-certificates curl fd-find git postgresql-client ripgrep \
    && ln -s /usr/bin/fdfind /usr/local/bin/fd \
    && rm -rf /var/lib/apt/lists/*

ENV BUN_INSTALL=/usr/local
RUN bun install -g @oh-my-pi/pi-coding-agent@19.4.4 \
    && install -d -o bun -g bun /workspace

USER bun
WORKDIR /workspace
ENV HOME=/tmp \
    OMP_CONFIG_DIR=/tmp/omp \
    PI_REQUEST_COMPRESSION=0 \
    OMP_SKIP_SETUP=1
