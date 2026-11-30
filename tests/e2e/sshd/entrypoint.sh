#!/bin/sh
set -eu
if [ -z "${AUTHORIZED_KEY:-}" ]; then
  echo "AUTHORIZED_KEY is required" >&2
  exit 2
fi
password="$(head -c 48 /dev/urandom | base64 | tr -d '\n')"
printf 'ops:%s\n' "$password" | chpasswd
unset password
printf '%s\n' "$AUTHORIZED_KEY" > /home/ops/.ssh/authorized_keys
chown ops:ops /home/ops/.ssh/authorized_keys
chmod 0600 /home/ops/.ssh/authorized_keys
ssh-keygen -A
exec /usr/sbin/sshd -D -e -p 22 \
  -o PubkeyAuthentication=yes \
  -o PasswordAuthentication=no \
  -o KbdInteractiveAuthentication=no \
  -o PermitRootLogin=no \
  -o AllowUsers=ops \
  -o AuthorizedKeysFile=/home/ops/.ssh/authorized_keys
