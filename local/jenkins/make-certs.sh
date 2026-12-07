#!/bin/bash
# Creates, once, a CA and a certificate for https://localhost and
# https://127.0.0.1, where the local artifact store answers, in DIR. They are
# kept across restarts, so a browser told to trust the CA keeps trusting it.
#
# A browser that trusts the CA must not be exposed to more than that: the CA
# may only vouch for localhost and 127.0.0.1 (name constraints), and its key is
# deleted once it has signed the one certificate, so nothing else can be
# signed with it. To renew, delete the volume DIR is on.
set -euo pipefail

dir="${1:?usage: make-certs.sh DIR}"
if [ -s "$dir/ca.crt" ] && [ -s "$dir/artifacts.crt" ] && [ -s "$dir/artifacts.key" ]; then
    exit 0
fi

mkdir -p "$dir"
cd "$dir"
openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -subj "/CN=ICT local stack CA" \
    -addext "basicConstraints=critical,CA:TRUE,pathlen:0" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -addext "nameConstraints=critical,permitted;DNS:localhost,permitted;IP:127.0.0.1/255.255.255.255" \
    -keyout ca.key -out ca.crt 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=localhost" \
    -keyout artifacts.key -out artifacts.csr 2>/dev/null
printf '%s\n' "subjectAltName=DNS:localhost,IP:127.0.0.1" "basicConstraints=CA:FALSE" \
    "keyUsage=digitalSignature,keyEncipherment" "extendedKeyUsage=serverAuth" > ext.cnf
openssl x509 -req -in artifacts.csr -CA ca.crt -CAkey ca.key -CAcreateserial \
    -days 825 -extfile ext.cnf -out artifacts.crt 2>/dev/null
rm -f ca.key artifacts.csr ext.cnf ca.srl
chmod 0600 artifacts.key
chmod 0644 ca.crt artifacts.crt
echo "local farm: created the artifact store's certificate (CA: $dir/ca.crt)"
