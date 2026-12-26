# Camera map export

Use this optional export to match selected cameras to network stations without giving a receiver access to the bridge API. It does not open a new port or start a stream. It uses the existing discovery response.

The MAC address comes from the device record. Verify that it matches one station on your network before you use it. A device can have more than one network interface.

## Configuration

Leave `CAMERA_MAP_CONFIG` unset to disable the export. To enable it, set it to the path of a read-only UTF-8 JSON file. The bridge reads this file at startup. An invalid configuration disables only the export.

```json
{
  "url": "https://collector.example:9443/v1/camera-map",
  "client_dns": "sender.example",
  "cameras": [
    {"name": "garden", "nickname": "Garden Camera"},
    {"name": "gate", "nickname": "Gate Camera"}
  ]
}
```

Use a unique alias in `name` and the exact camera nickname in `nickname`. Do not use a generated stream name. The list must be nonempty. The file limit is 64 KiB. The complete JSON message with all addresses present must fit in 1024 bytes.

Use an HTTPS URL with a lowercase DNS name. Omit credentials, query parameters and fragments. Put these PEM files in the same directory as the configuration file.

| File | Purpose |
| --- | --- |
| `ca.crt` | Dedicated trust bundle for both certificates |
| `tls.crt` | Bridge client certificate and any intermediate certificates |
| `tls.key` | Matching client private key |

Use separate certificates. Each leaf must have exactly one DNS SAN. The client SAN must equal `client_dns` and its only extended key usage must be client authentication. The receiver SAN must equal the URL host and its only extended key usage must be server authentication. The sender reads the files before each send. A change to the client certificate or trust bundle starts a new connection.

## Receiver contract

The sender uses one persistent HTTP/1.1 connection with TLS 1.3. It sends a POST with `Content-Type: application/json`, a fixed content length and two decimal headers. `X-Observed-At` is the original discovery time in UTC Unix seconds. `X-Discovery-Generation` identifies the discovery attempt. A new observation on the same connection increases both values. If two discoveries occur in one second, the sender opens a new connection.

```json
[{"name":"garden","mac":"020000000001"},{"name":"gate","mac":null}]
```

Rows follow the configured order. The sender uses 12 lowercase hexadecimal digits for a nonzero unicast address. A missing, excluded or ambiguous camera or an invalid address gives `null`. The bridge checks normalized names and addresses across all device records before it filters or renames cameras. An excluded device can make a match ambiguous. The exporter sends no nicknames and stores no inventory on disk.

1. Return an empty `204` within five seconds. Keep the connection open. A timeout, a redirect or any other response closes the connection.
2. Expect a snapshot after discovery and an unchanged repeat every 30 seconds. A repeat renews delivery only. A slow receiver can miss intermediate generations. Reset station comparisons after a generation gap.
3. Clear the map on disconnect or when delivery age exceeds 60 seconds. Reject future observations and observations older than `REFRESH_INTERVAL` plus five minutes (35 minutes by default). Reject modified repeats. Treat a new authenticated connection as a new session.
4. A failed discovery closes the connection. The sender can reconnect with the latest valid in-memory snapshot after a transport failure. A bridge restart requires fresh discovery.

Keep request bodies out of access logs. The exporter does not log the map or include it in metrics.
