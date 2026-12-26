FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libssl3 libcurl4 libpcre2-8-0 libxml2 libduktape207 libsnmp40 iputils-ping && rm -rf /var/lib/apt/lists/* && useradd --system --uid 10001 --create-home zabbix-proxy
# Use unprivileged ICMP sockets even under a container's empty capability bounding set.
RUN chmod u-s /usr/bin/ping && PATH="/usr/sbin:/sbin:$PATH" sh -c 'if command -v getcap >/dev/null 2>&1 && [ -n "$(getcap /usr/bin/ping)" ]; then setcap -r /usr/bin/ping; fi'
COPY bin/zabbix-proxy /usr/local/bin/
COPY templates/ /opt/zabbix-proxy/templates/
USER 10001
ENTRYPOINT ["zabbix-proxy"]
