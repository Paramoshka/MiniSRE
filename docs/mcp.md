# MCP for other agents

[Back to README](../README.md)

Another agent, such as one investigating a repository, can ask MiniSRE to check
live servers. MiniSRE exposes one MCP tool, `ask_sre`, over Streamable HTTP.

## Configure the server

Add this section to `hosts.yaml`:

```yaml
mcp:
  listen_address: 127.0.0.1:8787
  allowed_hosts: [web-1, db-1] # host IDs from hosts; add local if needed
  basic_auth:
    username: repo-agent
    password: "replace-me"
  # Optional. Without cert_file and key_file the server uses plain HTTP.
  tls:
    cert_file: tls/server.pem
    key_file: tls/server-key.pem
    # Optional: also require a client certificate signed by this CA.
    client_ca_file: tls/client-ca.pem
```

`listen_address`, `allowed_hosts` and `basic_auth` are required. `allowed_hosts` takes
IDs from `hosts`, not their addresses. Use `0.0.0.0:8787` or a specific
interface address to accept remote connections. Relative TLS paths are resolved
against the YAML file's directory. For a certificate issued by a private CA, put
the server certificate and any intermediates in `cert_file`; clients must trust
that CA.

Plain HTTP sends the password and all answers unencrypted. Use it only on
loopback or inside a VPN or another trusted network.

Start only the MCP server, or run it in the same process as the Telegram bot:

```bash
./mini-sre -config hosts.yaml -mcp
./mini-sre -config hosts.yaml -telegram -mcp
```

For the systemd user service, run `systemctl --user edit mini-sre.service` and add
this override. Do not edit the unit itself: the installer replaces it on update.

```ini
[Service]
ExecStart=
ExecStart=%h/mini-sre/mini-sre -config %h/mini-sre/hosts.yaml -telegram -mcp
```

Then restart the service and check that the log contains `mcp: listening on`:

```bash
systemctl --user restart mini-sre.service
journalctl --user -u mini-sre.service -n 20
```

The `mcp` section alone does not open a port; `-mcp` is always required.

### Update an existing installation

Update MiniSRE first, then add the `mcp` section and the override. Versions without
MCP support reject both, so the service, including the bot, would not start. Remove
both before going back to such a version. The installer keeps `hosts.yaml` and the
override on later updates.

With `-telegram -mcp`, an MCP startup error, such as an unavailable address or an
invalid certificate, stops the bot too.

Credential and `allowed_hosts` changes apply after the YAML file is saved; removing the `mcp` section
blocks all requests. Restart the process after changing the address or TLS files,
including after certificate renewal.

## Connect an agent

The endpoint is `/mcp`. For Claude Code:

```bash
claude mcp add --transport http mini-sre http://SERVER:8787/mcp \
  --header "Authorization: Basic $(printf '%s' 'repo-agent:replace-me' | base64 -w0)"
```

With TLS, use an `https://` URL whose host name or IP address is listed in the server
certificate's subject alternative names.

Claude Code takes certificates from environment variables, not from `claude mcp add`.
Set them before starting it:

```bash
# The server certificate is issued by a private CA that the system does not trust.
export NODE_EXTRA_CA_CERTS=/path/to/ca.pem

# The server sets client_ca_file. Basic authentication is still required.
export CLAUDE_CODE_CLIENT_CERT=/path/to/client.pem
export CLAUDE_CODE_CLIENT_KEY=/path/to/client-key.pem
```

They can also be stored under `env` in `~/.claude/settings.json`. See Claude Code's
[network configuration](https://code.claude.com/docs/en/network-config.md). Client
certificates have not been tested with Claude Code against this server; set up TLS
with basic authentication first, then add `client_ca_file`.

## Dialogs

`ask_sre` accepts `question` and an optional `dialog`. Each answer starts with a
dialog ID and ends with the checks performed. Pass the ID back to reply to a
clarifying question or ask a follow-up. Omit it to start a new dialog.

Dialogs are kept in memory: they expire after an hour without questions and are
lost on restart. At most 32 are kept; the least recently used idle dialog is
removed first. A dialog remembers its last 10 answered questions; repeat older
context when it matters. One dialog answers one question at a time, and up to four
investigations run concurrently.

An investigation is limited to five minutes. The server streams progress while it
works. If it fails or times out, the answer contains the raw observations already
collected, and that question is not saved in the dialog. Disconnecting cancels the
investigation. Check your client's tool timeout if calls end earlier.

## Access

The calling agent sends questions, not commands; MiniSRE chooses the checks. Lab
deployment and removal, throughput measurement, HTTP downloads and saving
pipeline output to files are blocked. Other [diagnostic tools](tools.md), including
reading files, run only on `allowed_hosts`; `local` must be listed explicitly. The
list does not affect CLI or Telegram. A `jump_host` does not need to be listed to
carry the connection.

The list limits where commands run, not what those hosts can reach: HTTP, DNS, ping
and port checks from an allowed host can target any address it can reach. A calling
agent misled by content in a repository could use `curl_http` to send data out or to
call an internal GET endpoint that changes state. Restrict outgoing traffic with a
firewall if that matters. The agent's own SSH and TLS private key files cannot be
read through `local`.

Answers go to the calling agent and its model provider. Configured passwords and
known runtime credentials are redacted. Other values that look like secrets are
[masked on a best-effort basis](tools.md#files), so some may remain.
Masking does not replace file permissions: connect as an unprivileged user that cannot
read files the calling agent must not see.

## Audit log

The server logs to stderr each question with the client address and dialog ID, every
check with its arguments and status, and the outcome. Failed logins are logged at most
once per 10 seconds with a count of suppressed entries. Secrets are masked in the same
way, and long text is truncated. Answers and tool output are not logged. For the user
service:

```bash
journalctl --user -u mini-sre.service | grep 'mcp:'
```

The server supports MCP protocol versions `2025-06-18` and `2025-11-25`.
