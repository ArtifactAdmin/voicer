# Voicer

Voicer is a tiny browser-based voice chat app: a Go WebRTC server plus a very small web frontend for joining a room and talking.

## Run it

```bash
go run .
```

Then open <http://localhost:8080>.

## Run it with Docker

```bash
docker build -t voicer .
docker run --rm -p 8080:8080 voicer
```

Then open <http://localhost:8080>.

If you're deploying to a host with a public IP, pass it through so the server can advertise usable ICE candidates:

```bash
docker run --rm -p 8080:8080 -e WEBRTC_PUBLIC_IP=203.0.113.10 voicer
```
