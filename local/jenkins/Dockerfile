# Jenkins for the local stack: runs the farm's own seed and worker pipelines
# from this checkout's farm/, mounted at /farm, so a local build takes the same
# path as a build on a build farm. See docs/user-guide/get-started/web-ui-quick-start.md.
FROM docker:27-cli AS dockercli

FROM jenkins/jenkins:lts-jdk21

USER root

# python3-yaml merges the local values into farm/config/farm.yaml, and
# socat forwards the upload step's localhost:$ARTIFACTS_PORT to the artifact
# store. The worker scripts need nothing else that the image lacks.
RUN apt-get update \
    && apt-get install -y --no-install-recommends python3-yaml socat \
    && rm -rf /var/lib/apt/lists/*

# The worker runs `docker pull` and `docker run` against the host's daemon,
# reached through the mounted socket.
COPY --from=dockercli /usr/local/bin/docker /usr/local/bin/docker

COPY plugins.txt /usr/share/jenkins/ref/plugins.txt
# jenkins-plugin-cli reads proxies only as Java system properties.
RUN proxy="${https_proxy:-${HTTPS_PROXY:-}}"; opts=""; \
    if [ -n "$proxy" ]; then \
        hostport="${proxy#*://}"; hostport="${hostport%%/*}"; \
        opts="-Dhttps.proxyHost=${hostport%:*} -Dhttps.proxyPort=${hostport##*:}"; \
    fi; \
    JAVA_OPTS="$opts" jenkins-plugin-cli --plugin-file /usr/share/jenkins/ref/plugins.txt

COPY casc.yaml /usr/share/jenkins/casc.yaml
# .override: the image's copy replaces the one in a JENKINS_HOME kept from an
# earlier run, so a rebuilt image brings its scripts along.
COPY init.groovy.d/ /usr/share/jenkins/ref/init.groovy.d/
COPY farm.local.yaml apply-farm-overrides.py make-certs.sh entrypoint.sh /usr/local/lib/local-farm/
RUN chmod 0755 /usr/local/lib/local-farm/*.sh /usr/local/lib/local-farm/*.py

ENV CASC_JENKINS_CONFIG=/usr/share/jenkins/casc.yaml

# Root, like the farm's agents are to the daemon: the socket is root's, and
# what a build leaves behind in the workspace is root-owned.
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/lib/local-farm/entrypoint.sh"]
