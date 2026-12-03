# A throwaway "server" for end-to-end tests: Docker-in-Docker plus sshd, root login by key.
FROM docker:28-dind
RUN apk add --no-cache openssh bash git curl openssl iproute2 \
 && ssh-keygen -A \
 && sed -i 's/^#\?PermitRootLogin.*/PermitRootLogin prohibit-password/' /etc/ssh/sshd_config \
 && mkdir -p /root/.ssh /etc/cron.d && chmod 700 /root/.ssh
COPY --chmod=755 <<'SH' /usr/local/bin/start
#!/bin/sh
/usr/sbin/sshd
exec dockerd-entrypoint.sh
SH
ENTRYPOINT ["/usr/local/bin/start"]
