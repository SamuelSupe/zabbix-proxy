FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates libssl3 libcurl4 libpcre2-8-0 libxml2 libduktape207 libsnmp40 && rm -rf /var/lib/apt/lists/* && useradd --system --uid 10001 --create-home zabbix-proxy
COPY bin/zabbix-proxy bin/mock-dataway /usr/local/bin/
USER 10001
ENTRYPOINT ["zabbix-proxy"]
