# BASE is the specs' base image (conftest.py, Engine.base_image), which carries openssh-server and shadow
ARG BASE
FROM ${BASE}
RUN adduser -D -s /bin/sh ops \
    && echo "ops:$(head -c 24 /dev/urandom | base64)" | chpasswd
COPY entrypoint.sh /entrypoint.sh
ENTRYPOINT ["/entrypoint.sh"]
