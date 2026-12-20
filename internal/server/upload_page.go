package server

import (
	"fmt"
	"html"
)

// RenderClientUploadPage returns a self-contained offline Vietnamese drag-and-drop upload page
// served at GET /upload so any lab PC can push files back to the LAN Deploy Server without admin login.
func RenderClientUploadPage(serverURL string) string {
	escURL := html.EscapeString(serverURL)
	return fmt.Sprintf(`<!doctype html>
<html lang="vi">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Gửi file về Server — LAN Deploy</title>
<style>
  :root { color-scheme: light dark; --bg:#0f172a; --card:#1e293b; --border:#334155; --text:#f8fafc; --muted:#94a3b8; --accent:#3b82f6; --ok:#22c55e; --err:#ef4444; }
  @media (prefers-color-scheme: light) {
    :root { --bg:#f8fafc; --card:#ffffff; --border:#e2e8f0; --text:#0f172a; --muted:#64748b; --accent:#2563eb; --ok:#16a34a; --err:#dc2626; }
  }
  * { box-sizing: border-box; }
  body { margin:0; font-family: system-ui, -apple-system, Segoe UI, Roboto, sans-serif; background:var(--bg); color:var(--text); min-height:100vh; display:flex; align-items:center; justify-content:center; padding:24px; }
  .wrap { width:100%%; max-width:640px; background:var(--card); border:1px solid var(--border); border-radius:14px; padding:24px; box-shadow:0 12px 32px rgba(0,0,0,.18); }
  h1 { margin:0 0 4px; font-size:20px; }
  .sub { margin:0 0 20px; font-size:13px; color:var(--muted); }
  .grid { display:grid; grid-template-columns:1fr 1fr; gap:12px; margin-bottom:16px; }
  @media (max-width:560px) { .grid { grid-template-columns:1fr; } }
  label { display:block; font-size:12px; font-weight:600; margin-bottom:6px; color:var(--muted); }
  input[type=text] { width:100%%; padding:9px 11px; border-radius:8px; border:1px solid var(--border); background:transparent; color:var(--text); font-size:14px; }
  .drop { border:2px dashed var(--border); border-radius:12px; padding:28px 16px; text-align:center; cursor:pointer; transition:border-color .15s, background .15s; }
  .drop.over { border-color:var(--accent); background:rgba(59,130,246,.08); }
  .drop strong { display:block; font-size:15px; margin-bottom:4px; }
  .drop span { font-size:12px; color:var(--muted); }
  .files { margin-top:14px; display:flex; flex-direction:column; gap:8px; }
  .file-row { display:flex; justify-content:space-between; align-items:center; gap:8px; padding:8px 10px; border:1px solid var(--border); border-radius:8px; font-size:13px; }
  .file-name { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; font-family:ui-monospace,Consolas,monospace; }
  .file-meta { color:var(--muted); font-size:12px; flex-shrink:0; }
  .bar { margin-top:14px; height:8px; border-radius:999px; background:var(--border); overflow:hidden; display:none; }
  .bar > div { height:100%%; width:0%%; background:var(--accent); transition:width .1s; }
  .actions { margin-top:16px; display:flex; gap:10px; align-items:center; }
  button { background:var(--accent); color:#fff; border:none; border-radius:8px; padding:10px 18px; font-size:14px; font-weight:600; cursor:pointer; }
  button:disabled { opacity:.5; cursor:not-allowed; }
  .btn-ghost { background:transparent; color:var(--text); border:1px solid var(--border); }
  .status { margin-top:14px; font-size:13px; min-height:20px; }
  .ok { color:var(--ok); }
  .err { color:var(--err); }
  .cli { margin-top:20px; padding-top:14px; border-top:1px solid var(--border); font-size:12px; color:var(--muted); }
  .cli code { display:block; margin-top:6px; padding:8px 10px; border-radius:8px; border:1px solid var(--border); font-family:ui-monospace,Consolas,monospace; overflow-x:auto; color:var(--text); }
</style>
</head>
<body>
<div class="wrap">
  <h1>Gửi file về LAN Deploy Server</h1>
  <p class="sub">Chọn hoặc kéo thả bất kỳ tệp nào (bài làm, ảnh, log, .zip...) để gửi thẳng về máy chủ <strong>%s</strong>.</p>

  <div class="grid">
    <div>
      <label for="sender">Tên máy / Học sinh / Mã SV (tuỳ chọn)</label>
      <input id="sender" type="text" placeholder="VD: May05 - Nguyen Van A">
    </div>
    <div>
      <label for="note">Ghi chú / Môn học / Ca thi (tuỳ chọn)</label>
      <input id="note" type="text" placeholder="VD: Bai thi Tin hoc">
    </div>
  </div>

  <div id="drop" class="drop">
    <strong>Kéo thả file vào đây hoặc bấm để chọn</strong>
    <span>Hỗ trợ chọn nhiều file cùng lúc — tối đa 2 GB mỗi file</span>
    <input id="fileInput" type="file" multiple hidden>
  </div>

  <div id="fileList" class="files"></div>
  <div id="bar" class="bar"><div id="barFill"></div></div>

  <div class="actions">
    <button id="sendBtn" disabled>Gửi lên Server</button>
    <button id="clearBtn" type="button" class="btn-ghost" disabled>Xóa danh sách</button>
  </div>
  <div id="status" class="status"></div>

  <div class="cli">
    Gửi nhanh từ dòng lệnh (Windows CMD / PowerShell / Linux / WinPE):
    <code>curl -F "sender=May01" -F "file=@duong-dan-file.zip" %s/api/uploads</code>
  </div>
</div>
<script>
(function() {
  var drop = document.getElementById('drop');
  var input = document.getElementById('fileInput');
  var listEl = document.getElementById('fileList');
  var sendBtn = document.getElementById('sendBtn');
  var clearBtn = document.getElementById('clearBtn');
  var statusEl = document.getElementById('status');
  var bar = document.getElementById('bar');
  var barFill = document.getElementById('barFill');
  var senderEl = document.getElementById('sender');
  var noteEl = document.getElementById('note');
  var files = [];

  try {
    senderEl.value = localStorage.getItem('ld_upload_sender') || '';
  } catch (e) {}

  function fmt(b) {
    if (!b) return '0 B';
    var u = ['B','KB','MB','GB'], i = 0, v = b;
    while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return (v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)) + ' ' + u[i];
  }

  function render() {
    listEl.innerHTML = '';
    for (var i = 0; i < files.length; i++) {
      var row = document.createElement('div');
      row.className = 'file-row';
      var name = document.createElement('span');
      name.className = 'file-name';
      name.textContent = files[i].name;
      var meta = document.createElement('span');
      meta.className = 'file-meta';
      meta.textContent = fmt(files[i].size);
      row.appendChild(name);
      row.appendChild(meta);
      listEl.appendChild(row);
    }
    sendBtn.disabled = files.length === 0;
    clearBtn.disabled = files.length === 0;
  }

  function addFiles(fileList) {
    for (var i = 0; i < fileList.length; i++) files.push(fileList[i]);
    statusEl.textContent = '';
    statusEl.className = 'status';
    render();
  }

  drop.addEventListener('click', function() { input.click(); });
  input.addEventListener('change', function() { addFiles(input.files); input.value = ''; });
  drop.addEventListener('dragover', function(e) { e.preventDefault(); drop.classList.add('over'); });
  drop.addEventListener('dragleave', function() { drop.classList.remove('over'); });
  drop.addEventListener('drop', function(e) {
    e.preventDefault();
    drop.classList.remove('over');
    if (e.dataTransfer && e.dataTransfer.files) addFiles(e.dataTransfer.files);
  });

  clearBtn.addEventListener('click', function() {
    files = [];
    statusEl.textContent = '';
    bar.style.display = 'none';
    render();
  });

  sendBtn.addEventListener('click', function() {
    if (files.length === 0) return;
    try { localStorage.setItem('ld_upload_sender', senderEl.value.trim()); } catch (e) {}

    var fd = new FormData();
    if (senderEl.value.trim()) fd.append('sender', senderEl.value.trim());
    if (noteEl.value.trim()) fd.append('note', noteEl.value.trim());
    fd.append('source', 'web');
    for (var i = 0; i < files.length; i++) {
      fd.append('file', files[i], files[i].name);
    }

    var xhr = new XMLHttpRequest();
    xhr.open('POST', '/api/uploads', true);
    sendBtn.disabled = true;
    clearBtn.disabled = true;
    bar.style.display = 'block';
    barFill.style.width = '0%%';
    statusEl.className = 'status';
    statusEl.textContent = 'Đang gửi lên Server...';

    xhr.upload.onprogress = function(e) {
      if (e.lengthComputable && e.total > 0) {
        var pct = Math.round((e.loaded / e.total) * 100);
        barFill.style.width = pct + '%%';
        statusEl.textContent = 'Đang gửi lên Server... ' + pct + '%% (' + fmt(e.loaded) + ' / ' + fmt(e.total) + ')';
      }
    };

    xhr.onload = function() {
      if (xhr.status >= 200 && xhr.status < 300) {
        var count = files.length;
        try {
          var parsed = JSON.parse(xhr.responseText);
          if (parsed && parsed.count) count = parsed.count;
        } catch (e) {}
        barFill.style.width = '100%%';
        statusEl.className = 'status ok';
        statusEl.textContent = 'Đã gửi thành công ' + count + ' tệp lên Server!';
        files = [];
        render();
      } else {
        var msg = 'HTTP ' + xhr.status;
        try {
          var errObj = JSON.parse(xhr.responseText);
          if (errObj && errObj.error) msg = errObj.error;
        } catch (e) {}
        statusEl.className = 'status err';
        statusEl.textContent = 'Gửi thất bại: ' + msg;
        sendBtn.disabled = false;
        clearBtn.disabled = false;
      }
    };

    xhr.onerror = function() {
      statusEl.className = 'status err';
      statusEl.textContent = 'Mất kết nối tới Server khi đang gửi tệp.';
      sendBtn.disabled = false;
      clearBtn.disabled = false;
    };

    xhr.send(fd);
  });
})();
</script>
</body>
</html>
`, escURL, escURL)
}
