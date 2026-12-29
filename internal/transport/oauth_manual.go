package transport

import (
	"html/template"
	"net/http"
	"time"
)

func renderManualCallback(w http.ResponseWriter, callback string, expires time.Time, allowed bool) {
	nonce := RandomID()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'; style-src 'nonce-"+nonce+"'; script-src 'nonce-"+nonce+"'")
	manualPage.Execute(w, struct {
		Nonce, Callback string
		Allowed         bool
		TTL             int64
	}{nonce, callback, allowed, time.Until(expires).Milliseconds()})
}

var manualPage = template.Must(template.New("manual").Parse(`<!doctype html>
<html lang="zh"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>CMDB · 远程终端授权</title>
<style nonce="{{.Nonce}}">
body{font:16px/1.65 system-ui;color:#173b3f;background:#f1f4f7;margin:0;padding:1rem}
main{max-width:30rem;margin:8vh auto;background:white;padding:clamp(1rem,5vw,2rem);border-radius:16px}
textarea,button{box-sizing:border-box;width:100%;border-radius:8px;padding:.8rem}
textarea{font:15px/1.5 monospace;border:1px solid #769394;overflow-wrap:anywhere;background:#f6fafa;color:inherit}
button{font:inherit;cursor:pointer;border:0;background:#176a71;color:white;margin-top:.75rem}
small{color:#475f63}h1{font-size:1.5rem}p{margin:.8rem 0}
</style></head>
<body><main><strong>CMDB / MCP</strong>
{{if .Allowed}}
<h1 id="title">已允许远程终端访问</h1>
<section id="result">
<p>将完整回调地址粘贴到正在等待登录的终端，按回车完成授权。</p>
<textarea id="callback" aria-label="回调地址" readonly rows="4" spellcheck="false" autocomplete="off">{{.Callback}}</textarea>
<button id="copy" type="button">复制授权结果</button>
<p id="feedback" role="status"></p>
<small>剩余 <span id="seconds">60</span> 秒 · 仅限本人使用，请勿转发。</small>
</section>
<script nonce="{{.Nonce}}">
const field = document.getElementById("callback");
const feedback = document.getElementById("feedback");
const deadline = Date.now() + {{.TTL}};
function expire() {
    field.value = "";
    field.textContent = "";
    document.getElementById("result").remove();
    document.getElementById("title").textContent = "授权结果已失效，请在终端重新登录";
    clearInterval(timer);
}
function tick() {
    const left = Math.ceil((deadline - Date.now()) / 1000);
    if (left <= 0) return expire();
    document.getElementById("seconds").textContent = left;
}
const timer = setInterval(tick, 250);
tick();
document.addEventListener("visibilitychange", () => {
    if (!document.hidden && field.isConnected) tick();
});
window.addEventListener("pagehide", () => { if (field.isConnected) expire(); });
document.getElementById("copy").addEventListener("click", async () => {
    if (Date.now() >= deadline) return expire();
    try {
        await navigator.clipboard.writeText(field.value);
        feedback.textContent = "已复制，请返回终端粘贴";
    } catch {
        field.focus();
        field.select();
        feedback.textContent = "请手动复制已选中的完整地址";
    }
});
</script>
{{else}}
<h1>已拒绝授权</h1><p>请返回终端，按 Ctrl+C 结束等待。</p>
{{end}}
</main></body></html>`))
