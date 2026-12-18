# step: pull the pinned base image
FROM node:24.22.1-bookworm-slim@sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c
ENV SOURCE_DATE_EPOCH=1793059200
# step: point apt at the Debian snapshot
RUN set -eux; \
    printf 'Acquire::Check-Valid-Until "false";\nAcquire::Retries "5";\n' > /etc/apt/apt.conf.d/10wb-snapshot; \
    printf 'Types: deb\nURIs: http://snapshot.debian.org/archive/debian/20261027T000000Z/\nSuites: bookworm bookworm-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\nTypes: deb\nURIs: http://snapshot.debian.org/archive/debian-security/20261027T000000Z/\nSuites: bookworm-security\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' > /etc/apt/sources.list.d/debian.sources
# step: install pinned system packages
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends git=1:2.39.5-0+deb12u3 ca-certificates=20250419~deb12u2 curl=7.88.1-10+deb12u15; \
    rm -rf /var/lib/apt/lists/*
# step: copy the Go checksums
COPY go.sha256 /tmp/go.sha256
# step: install the pinned Go toolchain
RUN set -eux; \
    arch="$(dpkg --print-architecture)"; \
    curl -fsSL -o /tmp/go.tar.gz "https://go.dev/dl/go1.27.3.linux-${arch}.tar.gz"; \
    grep "go1.27.3.linux-${arch}.tar.gz" /tmp/go.sha256 | sed "s# go1.27.3.linux-${arch}.tar.gz# /tmp/go.tar.gz#" | sha256sum -c -; \
    tar -C /usr/local -xzf /tmp/go.tar.gz; \
    ln -s /usr/local/go/bin/go /usr/local/bin/go; \
    ln -s /usr/local/go/bin/gofmt /usr/local/bin/gofmt; \
    rm -f /tmp/go.tar.gz /tmp/go.sha256
# step: install the pinned pnpm
RUN set -eux; \
    curl -fsSL -o /tmp/pnpm.tgz https://registry.npmjs.org/pnpm/-/pnpm-12.29.0.tgz; \
    echo "4548a52aa9ffc6cfe0e6c4f9cb3cd21a551743f2e9462bab8eb53de67a89c8d6  /tmp/pnpm.tgz" | sha256sum -c -; \
    npm install -g /tmp/pnpm.tgz; \
    rm -rf /tmp/pnpm.tgz /root/.npm
# step: copy the keyless profile manifest and lockfile
COPY profile/package.json profile/pnpm-workspace.yaml profile/pnpm-lock.yaml /opt/agent/
# step: install the dsh tool tree from the lockfile
RUN set -eux; \
    cd /opt/agent; \
    pnpm install --frozen-lockfile --config.package-import-method=copy; \
    rm -rf "$(pnpm store path)" /root/.cache /root/.local/share/pnpm /tmp/*
# step: copy the profile template
COPY profile/package.json profile/pnpm-workspace.yaml profile/cordis.yml profile/cordis.patch.yml /opt/wb-dsh-profile/
# step: link the profile to the tool tree
RUN ln -s /opt/agent/node_modules /opt/wb-dsh-profile/node_modules
# step: copy the manifest script
COPY manifest.sh recipe-digest /tmp/
# step: write the image manifest and fix permissions
RUN set -eux; \
    chmod 1777 /tmp; \
    mkdir -p /opt/wb-image; \
    sh /tmp/manifest.sh sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c 20261027T000000Z > /opt/wb-image/manifest.json; \
    rm -f /tmp/manifest.sh /tmp/recipe-digest; \
    chown -R root:root /opt; \
    chmod -R go-w,a+rX /opt
