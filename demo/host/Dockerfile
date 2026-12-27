FROM debian:13-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends iproute2 less openssh-server procps python3 \
 && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_*

COPY sshd.conf /etc/ssh/sshd_config.d/media.conf
COPY start-services /usr/local/sbin/start-services
COPY upload-api /srv/media/upload-api
COPY partner-sync /srv/media/partner-sync
COPY make-media.py /tmp/make-media.py

RUN useradd -m -s /bin/bash -p '*' media \
 && mkdir -p /srv/media/upload-api/spool /srv/media/upload-api/data /var/log/media \
 && cd /srv/media/partner-sync && python3 /tmp/make-media.py && rm /tmp/make-media.py \
 && chown -R media:media /srv/media /var/log/media

CMD ["/usr/local/sbin/start-services"]
