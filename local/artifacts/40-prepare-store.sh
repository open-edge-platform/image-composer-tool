#!/bin/sh
# nginx's entrypoint runs this as root before nginx starts: its worker
# processes store uploads, so they must own the store, and they check each
# upload against the password the Jenkins container generated.
set -eu
mkdir -p /srv/artifactory /srv/.incoming
chown nginx:nginx /srv /srv/artifactory /srv/.incoming

hash="$(mkpasswd -m sha512 -P 0 < /certs/upload.password)"
printf 'local-farm:%s\n' "$hash" > /etc/nginx/upload.htpasswd
chown root:nginx /etc/nginx/upload.htpasswd
chmod 0640 /etc/nginx/upload.htpasswd
