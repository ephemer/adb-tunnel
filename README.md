# adb-tunnel

Use an Android phone that is plugged into someone else's computer, anywhere in the world, as if it were plugged into yours: `adb install`, `adb shell`, logcat and Android Studio all work.

It needs no accounts, no port forwarding and nothing installed on either side. The traffic goes through a free [Cloudflare quick tunnel](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/do-more-with-tunnels/trycloudflare/).

## Usage

**On the computer with the phone**, plug the phone in by USB, enable USB debugging and accept the prompt on the phone. Then run:

```bash
./tunnel
```

It lists the connected devices and, once the tunnel is reachable, prints a line to send to the other person:

```
./tunnel https://some-random-words.trycloudflare.com/3f9c…
```

**On your computer**, run that line. The remote phone is then served on port 5038, next to your local adb server on 5037:

```bash
adb -P 5038 devices
adb -P 5038 install app.apk

export ANDROID_ADB_SERVER_PORT=5038   # or make plain `adb` use it in this shell
```

To have Android Studio see the remote phone, start it from that shell, e.g. `ANDROID_ADB_SERVER_PORT=5038 open -a "Android Studio"`. Use `-port` to pick another port.

Both sides keep running until you press Ctrl+C.

## How it works

The sharing side runs the adb server and exposes it through a Cloudflare quick tunnel as a WebSocket endpoint. Your side listens on a local port and carries each adb connection over its own WebSocket. If `adb` or `cloudflared` is not installed, it downloads them into the user cache folder (`~/Library/Caches/adb-tunnel`, `%LocalAppData%\adb-tunnel` or `~/.cache/adb-tunnel`), not system-wide.

## Security

**Anyone with the full URL gets a shell on the phone.** The random token at the end of the URL is the only protection, so share it privately and stop the tunnel when you are done. Each run creates a new URL and token.

## Building

```bash
go build -o tunnel .
GOOS=darwin GOARCH=arm64 go build -ldflags="-s -w" -o tunnel-darwin-arm64 .
GOOS=windows GOARCH=amd64 go build -ldflags="-s -w" -o tunnel-windows-amd64.exe .
```

A binary downloaded on macOS is quarantined because it is unsigned. Before running it:

```bash
xattr -d com.apple.quarantine tunnel; chmod +x tunnel
```

## Limitations

- Commands that open a port with `adb forward` open it on the sharing computer, not yours. scrcpy needs `--tunnel-host` and debugger attach needs the port tunnelled separately.
- If your adb and the sharing side's adb are different versions, your adb restarts the remote server on each connection. It still works, only slower. Keep platform-tools up to date.
- Tested on macOS. Windows and Linux builds are untested.
