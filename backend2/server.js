const http = require("http");

http.createServer((req, res) => {
    console.log("Backend 2 received:", req.url);

    if (req.url === "/health") {
        res.writeHead(200);
        res.end("ok");
        return;
    }

    setTimeout(() => {
        res.end("Response from Backend 2");
    }, 2000);

}).listen(3002, () => console.log("Backend 2 running"));