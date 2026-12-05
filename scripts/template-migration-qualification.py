#!/usr/bin/env python3
"""Import pinned upstream templates, collect live values, stop and restore their targets."""
import argparse
import hashlib
import ipaddress
import json
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
REVISION = "b90dda2ec5983a92c9671550b5e32947cf241cd2"  # Zabbix 7.4.16
TEMPLATES = {
    "mysql": ("db/mysql_agent2/template_db_mysql_agent2", "MySQL by Zabbix agent 2", "896cc9ed978ec9799ff9df7e3fa959c0068583201b8114cedc54f53520f6e6ca"),
    "postgres": ("db/postgresql_agent2/template_db_postgresql_agent2", "PostgreSQL by Zabbix agent 2", "a291e26026b76ddd9dae58a572e3ac9486ca5ad300da3978c0472201b7c6de2b"),
    "generic": ("net/generic_snmp/template_net_generic_snmp", "Network Generic Device by SNMP", "fc8851aa34269ba6d9502b25b534468977d8d1ffd68482e0f25170485792c75b"),
    "cisco": ("net/cisco/cisco_snmp/template_net_cisco_snmp", "Cisco IOS by SNMP", "3c660b4a6674fcc5626050730fd9254d739bbc968e5291adb1b9bdd02a438012"),
}
PING = {"mysql": 'mysql.ping["{$MYSQL.DSN}","{$MYSQL.USER}","{$MYSQL.PASSWORD}"]',
        "postgres": 'pgsql.ping["{$PG.CONNSTRING.AGENT2}","{$PG.USER}","{$PG.PASSWORD}","{$PG.DATABASE}"]'}
ALARMS = {"mysql": "MySQL: Service is down", "postgres": "PostgreSQL: Service is down",
          "generic": "Network Generic Device: Unavailable by ICMP ping", "cisco": "Cisco IOS: Unavailable by ICMP ping"}

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--templates", type=Path, help="directory of original YAML files (default: fetch upstream)")
parser.add_argument("--binary-dir", type=Path, default=ROOT / "bin")
parser.add_argument("--output", type=Path, default=ROOT / "test-results")
parser.add_argument("--image", default="zabbix-proxy-dev")
parser.add_argument("--subnet", default="172.29.165.0/24")
args = parser.parse_args()
args.output.mkdir(parents=True, exist_ok=True)
run = Path(tempfile.mkdtemp(prefix="template-migration-", dir=args.output.resolve()))
network = "zbx-" + run.name
subnet = ipaddress.ip_network(args.subnet)
containers = []
ips = {h: str(subnet[i]) for i, h in enumerate(TEMPLATES, 10)}
password = secrets.token_hex(16)

def docker(*command, check=True):
    p = subprocess.run(["docker", *map(str, command)], capture_output=True, text=True)
    if check and p.returncode:
        raise RuntimeError(p.stderr.strip() or p.stdout.strip())
    return p.stdout.strip()

def launch(label, image, command=(), options=()):
    name = network + "-" + label
    docker("run", "-d", "--name", name, "--network", network, "--network-alias", label,
           *options, image, *command)
    containers.append(name)
    return name

def wait_until(label, callback, seconds=120):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = callback()
        if result:
            return result
        time.sleep(1)
    raise RuntimeError("timed out waiting for " + label)

def rows():
    path = run / "receipts.jsonl"
    if not path.exists():
        return []
    return [json.loads(line) for line in path.read_text().splitlines() if line.endswith("}")]

def metrics(batch, host, key):
    return [r["point"] for r in batch if r["host"] == host and r["item_key"].split("[")[0] == key
            and r["event_kind"] in ("", "value")]

def numbers(batch, host, key):
    return [float(m[1]) for line in metrics(batch, host, key)
            if (m := re.fullmatch(re.escape(key) + r'(?:\.[^=]+)?=([0-9.eE+-]+)[ui]?', line.rsplit(" ", 2)[-2]))]

def check_samples():
    samples = rows()
    found = {}
    for host, key in (("mysql", "mysql"), ("postgres", "pgsql")):
        if 1 not in numbers(samples, host, key + ".ping") or not any(v > 0 for v in numbers(samples, host, key + ".uptime")):
            return None
        found[host] = {"ping": 1, "uptime_s": max(numbers(samples, host, key + ".uptime"))}
        sizes = numbers(samples, host, key + ".db.size")
        if not any(v > 0 for v in sizes):
            return None
        found[host]["discovered_db_bytes"] = int(max(sizes))
    lag = numbers(samples, "mysql", "mysql.replication.seconds_behind_master")
    checksums = numbers(samples, "postgres", "pgsql.dbstat.sum.checksum_failures.rate")
    if not lag or 0 not in checksums:
        return None
    found["mysql"]["replication_lag_s"] = lag[-1]
    found["postgres"]["checksum_failures_per_s"] = 0
    for host in ("generic", "cisco"):
        if (not any(host + "-fixture" in p for p in metrics(samples, host, "system.name"))
            or 1 not in numbers(samples, host, "icmpping") or 0 not in numbers(samples, host, "icmppingloss")
            or not any(v >= 0.0001 for v in numbers(samples, host, "icmppingsec"))):
            return None
        found[host] = {"sysName": host + "-fixture", "ping": 1, "loss_pct": 0,
                       "average_rtt_s": max(numbers(samples, host, "icmppingsec"))}
    if not numbers(samples, "generic", "net.if.status") or 37 not in numbers(samples, "cisco", "system.cpu.util"):
        return None
    found["generic"]["interface_status"] = int(numbers(samples, "generic", "net.if.status")[0])
    found["cisco"]["vendor_cpu_percent"] = 37
    return found

def phase(start, kind, expected_ids=None):
    batch = rows()[start:]
    ids = {}
    for host, title in ALARMS.items():
        key = PING[host].split("[")[0] if host in PING else "icmpping"
        expected = int(kind == "trigger_recovery")
        if expected not in numbers(batch, host, key) or (host not in PING and not expected and numbers(batch, host, key).count(0) < 3):
            return None
        if host not in PING and (100 * (1 - expected) not in numbers(batch, host, "icmppingloss")
                                  or not any((v > 0) == bool(expected) for v in numbers(batch, host, "icmppingsec"))):
            return None
        for row in batch:
            if row["host"] == host and row["event_kind"] == kind and f'df_title="{title}"' in row["point"]:
                fault = re.search(r'(?:^|,)df_fault_id=([^, ]+)', row["point"])[1]
                if expected_ids is None or expected_ids[host] == fault:
                    ids[host] = fault
                    break
    return ids if len(ids) == len(ALARMS) else None

def write(filename, body):
    (run / filename).write_text(body)
    return "/test/" + filename

imports, hosts = [], []
for host, (path, title, digest) in TEMPLATES.items():
    filename = Path(path).name + ".yaml"
    if args.templates:
        raw = (args.templates / filename).read_bytes()
    else:
        url = f"https://raw.githubusercontent.com/zabbix/zabbix/{REVISION}/templates/{path}.yaml"
        with urllib.request.urlopen(url, timeout=30) as response:
            raw = response.read()
    assert hashlib.sha256(raw).hexdigest() == digest, filename
    (run / filename).write_bytes(raw)
    imports.append("/test/" + filename)
    h = {"host": host, "templates": [title]}
    if host in PING:
        h.update(address="agent:10050", allowed_ips=[str(subnet)])
        prefix, dsn = ("MYSQL", "DSN") if host == "mysql" else ("PG", "CONNSTRING.AGENT2")
        h["macros"] = {f"{{${prefix}.{dsn}}}": "lab", f"{{${prefix}.USER}}": "", f"{{${prefix}.PASSWORD}}": ""}
        fast = [PING[host]]
        if host == "postgres":
            fast += [PING[host].replace("pgsql.ping", key) for key in ("pgsql.dbstat.sum", "pgsql.dbstat")]
    else:
        h["snmp_interfaces"] = [{"id": "snmp", "address": ips[host] + ":161", "version": "2c", "community": "lab"}]
        fast = ["icmpping", "icmppingloss", "icmppingsec"]
        if host == "cisco":
            fast += ["system.cpu.walk"]
    h["items"] = [{"key": k, "delay": "5s"} for k in fast]
    hosts.append(h)

for binary in ("mock-dataway", "zabbix-proxy"):
    shutil.copy2(args.binary_dir / binary, run / binary)
config = {"imports": imports, "hosts": hosts, "host_objects": {"enabled": False}, "workers": 24,
          "reload_mode": "manual", "state_dir": "/tmp/migration-state", "dataway": {"url": "http://sink:8080", "token_file": write("token", "test")}}
cfg = write("proxy.json", json.dumps(config))
mount = ["-v", f"{run}:/test"]
print("Evidence directory", run, flush=True)
docker("network", "create", "--internal", "--subnet", subnet, network)
try:
    report = json.loads(docker("run", "--rm", *mount, args.image, "/test/zabbix-proxy", "compatibility-report", "-config", cfg))
    assert report["status"] == "ready" and report["graph_validation"] == "passed", report["diagnostics"]
    write("import.json", json.dumps(report, indent=2))
    gtid = ["--gtid-mode=ON", "--enforce-gtid-consistency=ON"]
    source = launch("mysql-source", "mysql:8.4", ["--server-id=101", *gtid], options=["-e", "MYSQL_ROOT_PASSWORD=" + password])
    targets = [launch("mysql", "mysql:8.4", ["--server-id=102", *gtid], options=["--ip", ips["mysql"], "-e", "MYSQL_ROOT_PASSWORD=" + password, "-e", "MYSQL_ROOT_HOST=%"]),
               launch("postgres", "postgres:16", options=["--ip", ips["postgres"], "-e", "POSTGRES_INITDB_ARGS=--data-checksums", "-e", "POSTGRES_PASSWORD=" + password])]
    for host in ("generic", "cisco"):
        conf = "agentaddress udp:161\nrocommunity lab\nsysName " + host + "-fixture\n"
        if host == "cisco":
            for col in (5, 8):
                conf += f"override .1.3.6.1.4.1.9.9.109.1.1.1.1.{col}.1 integer 37\n"
        filename = host + ".conf"
        write(filename, conf)
        targets.append(launch(host, args.image, ["snmpd", "-f", "-Lo", "-C", "-c", "/snmp.conf"],
                              ["--ip", ips[host], "-v", f"{run / filename}:/snmp.conf:ro"]))
    # Named sessions keep DB passwords out of the gateway configuration and downstream keys.
    agent_conf = f"""Hostname=migration-agent
Server={subnet}
LogType=console
PidFile=/tmp/agent.pid
PluginSocket=/tmp/agent.plugin.sock
ControlSocket=/tmp/agent.control.sock
Plugins.PostgreSQL.System.Path=/usr/sbin/zabbix-agent2-plugin/postgresql
Plugins.PostgreSQL.Sessions.lab.Uri=tcp://postgres:5432
Plugins.PostgreSQL.Sessions.lab.User=postgres
Plugins.PostgreSQL.Sessions.lab.Password={password}
Plugins.Mysql.Sessions.lab.Uri=tcp://mysql:3306
Plugins.Mysql.Sessions.lab.User=root
Plugins.Mysql.Sessions.lab.Password={password}
"""
    write("agent.conf", agent_conf)
    launch("agent", "zabbix/zabbix-agent2:alpine-7.4-latest", ["-f", "-c", "/agent.conf"],
           ["--entrypoint", "/usr/sbin/zabbix_agent2", "-v", f"{run / 'agent.conf'}:/agent.conf:ro"])
    def sql(container, query, check=True):
        return docker("exec", "-e", "MYSQL_PWD=" + password, container, "mysql", "--protocol=tcp",
                      "-h127.0.0.1", "-uroot", "-Ns", "-e", query, check=check)

    for server in (source, targets[0]):
        wait_until("MySQL accepting TCP", lambda: sql(server, "select 1", check=False) == "1")
    sql(source, f"CREATE USER 'replica'@'%' IDENTIFIED BY '{password}'; GRANT REPLICATION SLAVE ON *.* TO 'replica'@'%'")
    sql(targets[0], f"CHANGE REPLICATION SOURCE TO SOURCE_HOST='mysql-source', SOURCE_USER='replica', "
                    f"SOURCE_PASSWORD='{password}', SOURCE_AUTO_POSITION=1, GET_SOURCE_PUBLIC_KEY=1; START REPLICA")
    sql(source, "CREATE DATABASE migration_probe; CREATE TABLE migration_probe.marker (id INT); INSERT INTO migration_probe.marker VALUES (1)")
    wait_until("replicated SQL row", lambda: sql(targets[0], "SELECT id FROM migration_probe.marker", check=False) == "1")
    wait_until("PostgreSQL accepting TCP", lambda: "accepting connections" in docker("exec", targets[1], "pg_isready", "-h", "127.0.0.1", check=False))
    launch("sink", args.image, ["/test/mock-dataway", "-output", "/test/receipts.jsonl"], mount)
    gateway_options = ["--user", "10001:10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                       "--sysctl", "net.ipv4.ping_group_range=10001 10001"]
    for path in ["/test/zabbix-proxy", "/test/token", cfg, *imports]:
        gateway_options += ["-v", f"{run / Path(path).name}:{path}:ro"]
    launch("gateway", args.image, ["/test/zabbix-proxy", "run", "-config", cfg], gateway_options)
    baseline = wait_until("healthy samples on all four hosts", check_samples, 200)
    print("Verified collection", baseline, flush=True)
    start = len(rows())
    docker("stop", "-t", "2", *targets)
    problems = wait_until("four official PROBLEM events and failed measurements", lambda: phase(start, "trigger_problem"))
    print("Verified four problems", flush=True)
    start = len(rows())
    docker("start", *targets)
    recovery = wait_until("four matching recoveries and healthy measurements", lambda: phase(start, "trigger_recovery", problems), 180)
    result = {"gateway_sha256": hashlib.sha256((run / "zabbix-proxy").read_bytes()).hexdigest(),
              "revision": REVISION, "sha256": {k: v[2] for k, v in TEMPLATES.items()}, "import": report["counts"],
              "baseline": baseline, "problem_ids": problems, "recovery_ids": recovery, "receipts": len(rows())}
    write("result.json", json.dumps(result, indent=2))
    print(json.dumps(result, indent=2))
finally:
    for container in reversed(containers):
        docker("rm", "-fv", container, check=False)
    docker("network", "rm", network, check=False)
    (run / "agent.conf").unlink(missing_ok=True)
