# Paired mode: what it does, what it protects, what it does not

Pairing links the **old** and the **new** server for one migration with a one-time code.
It is optional: everything still works without it (copy the report by hand, use the SSH check).

## What crosses the link

| Direction | What | Why |
|---|---|---|
| old to new | the scan report (the same file `hopover scan` writes: no secret values) | no `scp` needed |
| old to new | container names and states, every 5 s | live "Old server" panel, "quiet" warning |
| new to old | acknowledgements, pings, goodbye | nothing else |

The old server **never runs, reads or acts on anything the new server sends**. The client accepts only
`ack`, `ping` and `bye` frames; any other frame closes the link (test: `TestOldServerNeverReadsCommands`).
Approvals, rollback and enable-jobs are not part of the link and stay where they were.

## How to use it

On the new server, either `hopover pair start` (before the migration page exists: receives the report) or
`hopover watch --pair ...` and press "Open pairing" on the page. Open TCP port 8686 (or `--port` / `--pair-addr`)
on the new server's firewall. On the old server:

```bash
sudo hopover pair join --to NEW_IP:8686 --report hopover-report.json
# or scan and pair in one go:
sudo hopover scan --pair-to NEW_IP:8686
```

Paste the code when asked. It is never taken from the command line (`ps` would show it); `HOPOVER_PAIR_CODE`
or `--code-file` also work. Compare the certificate fingerprint both sides print. When you are done, press
"Close pairing" (or Ctrl-C `pair start`): the port closes and the old side stops for good.

## Design

- **Transport:** TLS 1.3 from the Go standard library. The new server makes a throw-away ECDSA certificate in
  memory for each pairing; it is never written to disk.
- **The code** (`HOP1-` + 55 letters) holds a 128-bit secret, the hash of the certificate's public key, and a
  2-byte check so a typo is caught before any connection. The old side pins that hash: it will not send a single
  byte to a server presenting any other certificate.
- **Proof of the secret** is an HMAC bound to the TLS session (RFC 5705 exporter) and to the role, so a recorded
  proof cannot be replayed on another connection or reflected back. The new side proves it knows the secret too.
- **One use, short life:** the code works once, expires after 10 minutes, and dies after 3 wrong proofs. When it
  is used up, expired or dead and nobody is paired, the port closes.
- **Reconnecting:** after pairing, a random 256-bit session key (memory only, on both sides) lets the old side
  reconnect after a network break. Restarting either process means pairing again. There are no long-lived
  credentials on disk.
- **Limits:** frame types and sizes are checked before anything is parsed (report 16 MiB, status 64 KiB),
  at most 8 half-open connections, 15 s to finish the handshake, 45 s of silence drops the link.
- **A received report** is checked (must parse as a Hopover report), written with mode 0600, and never replaces
  an existing file: a selection made from the old report would stop matching.
- **The page** never receives the code except in the one answer to "Open pairing"; a reload does not bring it
  back. All pairing routes need the page session and the CSRF token.

## What it does not protect against

- Someone who can reach the port during the ten minutes and **burns the code** with three wrong guesses can stop
  your pairing (not take it over). Open pairing again for a new code.
- Someone who **sees the code** (shoulder, chat log) within its life can pair before you. It is one use, and both
  sides show the other's name and address: if you did not expect the peer, press Close.
- The old server's **name is not verified**: it is what the old side calls itself. The address is what the new
  side saw. The code, not the name, is the proof.
- Anyone who can already run commands as root on either server. Pairing adds no new power for them, and no new
  power for a stranger: nothing sent over it is ever executed.
- Traffic analysis: an observer can see that two servers talked, when and roughly how much.
