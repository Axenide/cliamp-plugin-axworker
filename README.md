# cliamp-plugin-axworker

Axworker sends now-playing metadata from [Cliamp](https://github.com/bjarneo/cliamp)
to a Cloudflare Worker, for example to display what you're listening to on your
website. It runs as a WebAssembly plugin on Cliamp 3.

## Build and install

From this checkout, with **Cliamp 3.0+** and **Go 1.26+**:

```sh
cliamp plugins build .
cliamp plugins check ./axworker.wasm
cliamp plugins install ./axworker.wasm
```

Review and approve the permissions at install, then restart Cliamp. If you
already have a built `axworker.wasm`, you can install it without Go.

Upgrading from Lua? The plugin still uses the ID `axworker`, so it keeps the
same configuration section and cover cache. Cliamp 3 ignores the old `.lua`
file and requires a new approval for the Wasm file.

## Configure

Run `cliamp plugins setup axworker`, or edit `~/.config/cliamp/config.toml`:

```toml
[plugins.axworker]
worker_url = "https://your-worker.example.workers.dev"
secret = "$PLAYER_SECRET"
heartbeat = 60
lookup_covers = true
```

Set `PLAYER_SECRET` in the environment that launches Cliamp, or enter the secret
in the setup wizard to store it separately. An existing literal `secret` in
`config.toml` still works if no secret has been saved through the wizard.

Axworker needs `http` to send updates and look up cover art, `credentials` to
read the saved Worker secret, and `fs` for optional debug output.

Inspect the current state of the running plugin with:

```sh
cliamp plugins call axworker status
cliamp plugins logs axworker
```

## Updates and cover art

Updates are sent to `POST /update` as JSON with `Authorization: Bearer <secret>`:

```json
{
  "title": "Song",
  "artist": "Artist",
  "album": "Album",
  "coverUrl": "https://...",
  "url": "https://...",
  "playing": true
}
```

Axworker sends updates on track changes, playback transitions and radio metadata
changes, and sends a heartbeat while playing (every 60 seconds by default).
Failed updates are retried after five seconds.

The first update doesn't wait for cover art. If a cover is found, Axworker sends
a second update. For YouTube and YouTube Music, it checks `maxresdefault.jpg`
and `hq720.jpg` before falling back to `mqdefault.jpg`. For other tracks it
searches iTunes, then Deezer, by artist and album (or title if there is no album).
It skips those searches for live radio. Results are cached in Cliamp's plugin
store, up to 200 entries. Set `lookup_covers = false` to disable cover lookups.

## Local development

To send directly to a local Worker, explicitly allow its IP and port in Cliamp:

```toml
[plugins]
allowed_private_addresses = ["127.0.0.1:8787"]

[plugins.axworker]
worker_url = "http://127.0.0.1:8787"
secret = "devsecret"
```

To inspect the payload without sending it from Cliamp, use debug mode:

```toml
[plugins.axworker]
debug = true
debug_file = "/home/you/.local/share/cliamp/axworker-state.json"
lookup_covers = false
```

Replace `/home/you` with your actual home directory. Set `debug_file` to an
absolute path that Cliamp lets plugins write, such as a file in its data
directory. In Wasm, Axworker can't read `HOME` to infer the old default path.
Optionally run `./watcher.sh` to forward the file to a local Worker. If you use
a different path, pass it to the watcher via `AXWORKER_STATE_FILE`.

## Tests

```sh
go test ./...
cliamp plugins build .
cliamp plugins check ./axworker.wasm
cliamp plugins test ./axworker.wasm
```

The Go tests cover playback events, retries, cover lookups and the cache using
fake host services. `cliamp plugins test` checks that the Wasm guest initializes
and handles lifecycle events in Cliamp's diagnostic host.
