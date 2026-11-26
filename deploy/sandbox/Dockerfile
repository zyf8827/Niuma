# Mendora 默认 Agent 执行沙箱镜像（参考 dt-deploy-platform/docker/ai-agent-runtime）
# 在可联网构建机上构建（APT / PyPI / Node.js / npm 均使用国内镜像源），内网主机通过 docker save/load 导入；运行时断网不拉取镜像。
# 构建：docker build -t mendora-agent-runtime:3.12 deploy/sandbox

ARG PYTHON_IMAGE=python:3.12-slim
FROM ${PYTHON_IMAGE}

ARG DEBIAN_FRONTEND=noninteractive
ARG APP_UID=10001
ARG APP_GID=10001
ARG PIP_INDEX_URL=https://pypi.tuna.tsinghua.edu.cn/simple

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1 \
    PIP_NO_CACHE_DIR=1 \
    PIP_INDEX_URL=${PIP_INDEX_URL} \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8

# APT 切换清华镜像源（Debian 12 bookworm 基础镜像使用 deb822 格式 sources）
RUN sed -i 's@deb.debian.org@mirrors.tuna.tsinghua.edu.cn@g' /etc/apt/sources.list.d/debian.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates curl wget git jq ripgrep fd-find tree file less \
        unzip zip p7zip-full unrar-free gzip bzip2 xz-utils zstd \
        procps diffutils patch gawk dateutils dos2unix moreutils bsdextrautils \
        xmlstarlet miller sqlite3 postgresql-client locales tzdata \
        ffmpeg imagemagick sox libsox-fmt-all mediainfo libimage-exiftool-perl webp \
        ghostscript poppler-utils qpdf pandoc \
        fontconfig fonts-dejavu-core fonts-noto-cjk \
        libmagic1 libatomic1 libglib2.0-0 libgomp1 \
    && ln -sf "$(command -v fdfind)" /usr/local/bin/fd \
    && sed -i 's/^# *\(zh_CN.UTF-8 UTF-8\)/\1/' /etc/locale.gen \
    && grep -q '^zh_CN.UTF-8 UTF-8' /etc/locale.gen || echo 'zh_CN.UTF-8 UTF-8' >> /etc/locale.gen \
    && locale-gen && fc-cache -f \
    && rm -rf /var/lib/apt/lists/*

# 安装 Node.js Active LTS + pnpm
ARG NODE_VERSION=22.14.0
RUN set -eux; \
    arch="$(uname -m)"; \
    case "$arch" in \
      x86_64) node_arch=linux-x64 ;; \
      aarch64) node_arch=linux-arm64 ;; \
      *) echo "Unsupported arch: $arch" >&2; exit 1 ;; \
    esac; \
    curl -fsSL "https://mirrors.tuna.tsinghua.edu.cn/nodejs-release/v${NODE_VERSION}/node-v${NODE_VERSION}-${node_arch}.tar.xz" -o /tmp/node.tar.xz; \
    tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1; \
    rm -f /tmp/node.tar.xz; \
    npm install -g --omit=dev --registry=https://registry.npmmirror.com pnpm; \
    ln -sfn /usr/local/lib/node_modules /node_modules; \
    npm cache clean --force && rm -rf /root/.npm /root/.cache /tmp/*

# 非 root 运行身份 10001:10001；仅 /workspace 可读写，所有源码与外部文件统一只读挂载至 /readonly
RUN groupadd --gid "${APP_GID}" --system agent \
    && useradd --uid "${APP_UID}" --gid "${APP_GID}" --system --create-home --home-dir /home/agent --shell /bin/bash agent \
    && mkdir -p /workspace /readonly/repos /readonly/attachments /readonly/kb /readonly/external \
    && chown "${APP_UID}:${APP_GID}" /workspace

COPY requirements.txt /tmp/requirements.txt
RUN pip install --upgrade pip setuptools wheel \
    && pip install -r /tmp/requirements.txt \
    && rm -f /tmp/requirements.txt

# 预配置 matplotlib 中文字体 + 预下载 RapidOCR 离线模型
RUN python3 -c "from pathlib import Path; import matplotlib; p=Path(matplotlib.matplotlib_fname()); p.write_text(p.read_text()+'\nfont.sans-serif: Noto Sans CJK SC, DejaVu Sans\naxes.unicode_minus: False\n', encoding='utf-8')" \
    && rapidocr download_models

USER ${APP_UID}:${APP_GID}
WORKDIR /workspace
CMD ["sleep", "infinity"]
