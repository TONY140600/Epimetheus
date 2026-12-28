// A local echo WebSocket server and a client that reaches it through Epimetheus. No account needed.
import http from "node:http";
import { createHash, randomBytes } from "node:crypto";

// Short text frames only (under 126 bytes), which is all this trial sends.
const frame = (text, mask) => {
  const data = Buffer.from(text), head = Buffer.from([0x81, data.length | (mask ? 0x80 : 0)]);
  if (!mask) return Buffer.concat([head, data]);
  const key = randomBytes(4);
  return Buffer.concat([head, key, data.map((b, i) => b ^ key[i % 4])]);
};
const read = (buf) => {
  const masked = buf[1] & 0x80, start = masked ? 6 : 2, data = buf.subarray(start, start + (buf[1] & 0x7f));
  return (masked ? data.map((b, i) => b ^ buf[2 + (i % 4)]) : data).toString();
};

const server = http.createServer();
server.on("upgrade", (req, socket) => {
  const accept = createHash("sha1").update(req.headers["sec-websocket-key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").digest("base64");
  socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
  socket.on("data", (b) => socket.write(frame("echo: " + read(b))));
  socket.on("error", () => {});
});

server.listen(9100, "127.0.0.1", () => {
  const req = http.request("http://127.0.0.1:8787/echo/ws", {
    headers: { Connection: "Upgrade", Upgrade: "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": randomBytes(16).toString("base64") },
  });
  const end = (msg) => { console.log(msg); process.exit(0); };
  req.on("upgrade", (res, socket) => {
    console.log("connection opened through Epimetheus");
    socket.on("data", (b) => end("received -> " + read(b)));
    socket.write(frame("ciao", true));
  });
  req.on("response", (res) => end("not opened: HTTP " + res.statusCode));
  req.on("error", (e) => end("is the proxy running? " + e.message));
  console.log("asking to open a WebSocket: it waits for your approval");
  req.end();
});
