#!/usr/bin/env python3
"""Verify real Windows producer artifacts against decoded mock DataWay receipts."""
import argparse
import json
import pathlib
import re

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('--manifest', type=pathlib.Path, required=True)
parser.add_argument('--receipts', type=pathlib.Path, required=True)
parser.add_argument('--output', type=pathlib.Path, required=True)
args = parser.parse_args()
manifest = json.loads(args.manifest.read_text(encoding='utf-8-sig'))
assert manifest['producer_state'] == 'events_written' and manifest['windows'].startswith('Microsoft Windows'), 'real Windows producer metadata required'
receipts = [json.loads(line) for line in args.receipts.read_text().splitlines()]
results = []
for event in manifest['events']:
    matching = []
    for row in receipts:
        if row.get('host') != manifest['host'] or row.get('item_key') != manifest['item_key'] or row.get('path') != '/v1/write/logging':
            continue
        point = row['point']
        message = re.search(r'(?: |,)message=("(?:[^"\\]|\\.)*")', point)
        if message and event['message'] in json.loads(message[1]):
            matching.append(point)
    assert matching, 'missing event: ' + event['message']
    for point in matching:
        assert 'zabbix_log_source=' + json.dumps(event['source']) in point, point
        assert f'zabbix_logeventid={event["event_id"]}i' in point, point
        assert f'zabbix_severity={event["severity"]}i' in point, point
        assert f'zabbix_log_timestamp={event["timestamp"]}i' in point, point
    results.append({'event_id': event['event_id'], 'receipts': len(matching), 'metadata_preserved': True})
args.output.write_text(json.dumps({'passed': True, 'windows': manifest['windows'], 'agent_version': manifest['agent_version'], 'agent_sha256': manifest['agent_sha256'], 'events': results}, indent=2))
print(args.output)
