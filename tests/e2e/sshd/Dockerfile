FROM alpine:3.22
RUN apk add --no-cache openssh-server openssh-client \
 && adduser -D -h /home/ops -s /bin/sh ops \
 && mkdir -p /run/sshd /home/ops/.ssh \
 && chown -R ops:ops /home/ops/.ssh \
 && chmod 0700 /home/ops/.ssh
COPY entrypoint.sh /usr/local/bin/e2e-sshd
RUN chmod 0755 /usr/local/bin/e2e-sshd
EXPOSE 22
ENTRYPOINT ["/usr/local/bin/e2e-sshd"]
