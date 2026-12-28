FROM debian:13-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends openssh-server postgresql procps python3-psycopg2 \
 && rm -rf /var/lib/apt/lists/* \
 && useradd -m -s /bin/bash -p '*' ops && mkdir -p /srv/orders /var/log/orders && chown ops /var/log/orders
COPY sshd.conf /etc/ssh/sshd_config.d/ops.conf
COPY app.py /srv/orders/app.py
COPY start-services /usr/local/sbin/start-services
CMD ["/usr/local/sbin/start-services"]
