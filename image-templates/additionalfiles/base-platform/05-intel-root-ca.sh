#!/bin/bash
# First-boot provisioning script: trust Intel's Root CA certificates behind Intel's
# corporate proxy. Runs before the OEP Installer unit, whose K3s, Docker and Go
# downloads are HTTPS and otherwise fail with "unable to get local issuer
# certificate", because the proxy (proxy-dmz.intel.com) TLS-intercepts and
# re-signs traffic with Intel's internal CA chain.
#
# Does nothing unless the configured proxy host is under intel.com, so the image
# is unaffected on any other network. The proxy variables come from the systemd
# default environment ICT writes from systemConfig.proxy.
set -euo pipefail

proxy_host() {
	local proxy_url host
	proxy_url="${https_proxy:-${HTTPS_PROXY:-${http_proxy:-${HTTP_PROXY:-}}}}"
	[[ -n "$proxy_url" ]] || return 0
	host="${proxy_url#*://}"
	host="${host##*@}"
	host="${host%%/*}"
	if [[ "$host" == \[* ]]; then
		host="${host#\[}"
		host="${host%%]*}"
	else
		host="${host%%:*}"
	fi
	echo "$host"
}

host="$(proxy_host)"
case "${host,,}" in
*.intel.com | intel.com) ;;
*)
	echo "No Intel corporate proxy configured; not installing Intel Root CA certificates"
	exit 0
	;;
esac

# SHA-256 fingerprints of Intel's root CAs (Intel SHA256 Root CA, Intel SHA384 Root
# CA, Intel Proxy Root CA). A certificate is installed only if it is one of these
# roots or chains to one, so a tampered download cannot add a trust anchor. If Intel
# replaces a root, update the fingerprint here; the script fails closed until then.
pinned_roots=(
	59:5D:0E:90:B5:9D:FB:BB:8D:83:5D:0B:3E:7D:34:FF:B5:C7:AB:F0:55:3D:1A:4E:D5:CA:B6:31:30:7B:63:ED
	71:70:10:AF:2B:D6:CC:62:2E:31:0A:48:E8:BE:B0:1E:3F:E8:5B:42:05:DC:EF:16:09:25:CC:A5:08:44:6F:04
	17:F8:E1:F0:34:A3:FA:75:18:0C:47:9B:E0:A7:42:3E:B6:0E:00:2E:59:03:AC:2D:A1:B8:5D:74:C5:8E:29:6A
)

is_pinned_root() {
	local fp pinned
	fp="$(openssl x509 -in "$1" -noout -fingerprint -sha256 2>/dev/null)" || return 1
	fp="${fp#*=}"
	for pinned in "${pinned_roots[@]}"; do
		[[ "${fp^^}" == "$pinned" ]] && return 0
	done
	return 1
}

# Accept only an unexpired CA certificate that is a pinned root or is signed by one.
# The system trust sources are disabled so nothing but the pinned roots can anchor it.
# Intel's chain bundle also ships superseded intermediates, so a failing certificate
# is skipped; the script fails only if none passes.
valid_intel_ca() {
	openssl x509 -in "$1" -noout -checkend 0 >/dev/null 2>&1 &&
		openssl x509 -in "$1" -noout -ext basicConstraints 2>/dev/null | grep -qi 'CA:TRUE' &&
		{ is_pinned_root "$1" ||
			openssl verify -no-CAfile -no-CApath -no-CAstore -CAfile "$roots_file" "$1" >/dev/null 2>&1; }
}

install_valid_certs() {
	local cert_dir=/usr/local/share/ca-certificates/intel cert installed=0
	mkdir -p "$cert_dir"
	while IFS= read -r -d '' cert; do
		if is_pinned_root "$cert"; then
			openssl x509 -in "$cert" >>"$roots_file"
		fi
	done < <(find "$1" -name '*.crt' -print0)
	while IFS= read -r -d '' cert; do
		# Re-encode so only the validated first certificate is installed, even if the
		# file carries more.
		if valid_intel_ca "$cert" && openssl x509 -in "$cert" -out "$cert_dir/$(basename "$cert")"; then
			installed=1
		else
			echo "skipping $cert: not an unexpired Intel CA certificate chaining to a pinned root" >&2
		fi
	done < <(find "$1" -name '*.crt' -print0)
	if [[ "$installed" -eq 0 ]]; then
		echo "error: no certificate under $1 passed validation" >&2
		exit 1
	fi
	# Refresh now: the HTTPS downloads below may need the certificates just installed.
	update-ca-certificates
}

# certificates.intel.com is Intel's own distribution point; it is reached directly
# because the proxy does not forward it. The chain archive is fetched over plain
# HTTP so that downloading it does not depend on the chain it installs; its
# contents are authenticated against the pinned roots above. python3 extracts it,
# since the images do not install unzip.
echo "Intel corporate proxy ($host) detected; installing Intel Root CA certificates"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
roots_file="$stage/roots.pem"
: >"$roots_file"

base=certificates.intel.com/repository/certificates
for attempt in 1 2 3 4 5; do
	curl -fsSL --max-filesize 1048576 --noproxy certificates.intel.com -o "$stage/chain.zip" \
		"http://$base/IntelSHA2RootChain-Base64.zip" && break
	[[ "$attempt" -lt 5 ]] || exit 1
	echo "attempt $attempt failed; retrying" >&2
	sleep 10
done
# Extract only the .crt members, and only after checking their declared sizes, so a
# tampered archive cannot fill the disk.
python3 -I - "$stage/chain.zip" "$stage/chain" <<'PY'
import sys, zipfile
src, dst = sys.argv[1:]
with zipfile.ZipFile(src) as z:
    members = z.infolist()
    certs = [m for m in members if m.filename.endswith(".crt")]
    if len(members) > 64 or sum(m.file_size for m in certs) > 1 << 20:
        sys.exit("error: certificate archive is larger than expected")
    for m in certs:
        z.extract(m, dst)
PY
install_valid_certs "$stage/chain"

mkdir -p "$stage/sha384"
curl -fsSL --max-filesize 1048576 --noproxy certificates.intel.com -o "$stage/sha384/IntelSHA384RootCA-Base64.crt" \
	"https://$base/IntelSHA384RootCA-Base64.crt"
install_valid_certs "$stage/sha384"

# Some Intel proxies (for example srrproxy*.prxy.ice.intel.com) sign with a chain that
# ends at "Intel Proxy Root CA", which is not in the bundles above. Not every site
# uses it, so a failure to fetch it is only a warning.
mkdir -p "$stage/proxy"
if curl -fsSL --max-filesize 1048576 --noproxy certificates.intel.com -o "$stage/proxy/IntelProxyRootCA-base64.crt" \
	"https://$base/IntelProxyRootCA-base64.crt"; then
	install_valid_certs "$stage/proxy"
else
	echo "warning: could not fetch the Intel Proxy Root CA; continuing without it" >&2
fi
