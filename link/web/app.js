"use strict";

const $ = id => document.getElementById(id);
const statusLabel = document.querySelector(".status");
const buttons = document.querySelectorAll("[data-action]");
const tokenKey = "sniplink.session";
const historyView = location.pathname === "/history";
$(historyView ? "historyTab" : "sharingTab").setAttribute("aria-current", "page");
$("sharing").hidden = historyView;
if (historyView) {
  document.title = "剪贴板历史 · SnipLink";
  document.body.classList.add("historyView");
}
let token = location.hash.slice(1);
if (token) history.replaceState(null, "", location.pathname);
try {
  if (token) sessionStorage.setItem(tokenKey, token);
  else token = sessionStorage.getItem(tokenKey);
} catch {
  // The original link still works if session storage is unavailable.
}

const states = {
  idle: ["搜索中", "busy", "暂未发现可配对的电脑",
    "请在同一局域网的另一台电脑上打开「共享剪贴板」。"],
  connecting: ["连接中", "busy", "正在连接另一台电脑",
    "请保持两台电脑上的「共享剪贴板」页面打开。"],
  confirm: ["待配对", "busy", "输入配对码",
    "请输入另一台电脑上显示的 8 位配对码。"],
  waiting: ["待确认", "busy", "请在另一台电脑上确认",
    "配对码已提交。请在另一台电脑上核对本机名称和地址，允许配对。"],
  connected: ["已连接", "active", "正在共享剪贴板",
    "在任一台电脑上复制文字或图片，即可在另一台粘贴。"],
  reconnecting: ["重新连接中", "busy", "等待另一台电脑上线",
    "请确认两台电脑都已开启共享。重新连接后会自动恢复同步。"],
  paused: ["已暂停", "paused", "剪贴板共享已暂停",
    "恢复共享后，只会同步新复制的内容。"],
  offline: ["无法连接", "error", "无法连接本机服务",
    "请从本机 SnipLink 菜单重新打开「共享剪贴板」。"]
};

let displayed, controlError = "", timer, pending, saving = false;
const defaultPrivacy = $("privacy").textContent;

function setText(element, value) {
  if (element.textContent !== value) element.textContent = value;
}

function showNotice() {
  const text = controlError || displayed?.error || "";
  $("notice").hidden = !text;
  setText($("notice"), text);
}

// Keep rows stable across discovery polls and treat every LAN name as text.
function drawDevices(devices) {
  const list = $("devices");
  const rows = new Map(Array.from(list.children, row => [row.dataset.address, row]));
  devices.forEach(({name, address, platform}, i) => {
    let row = rows.get(address);
    if (!row) {
      row = $("device").content.firstElementChild.cloneNode(true);
      row.dataset.address = address;
      row.querySelector("button").onclick = () => refresh({action: "join", address});
    }
    rows.delete(address);
    setText(row.querySelector("strong"), name);
    setText(row.querySelector("small"), [platform, address].filter(Boolean).join(" · "));
    row.querySelector("button").setAttribute("aria-label", "连接 " + name + " " + address);
    if (list.children[i] !== row) list.insertBefore(row, list.children[i] || null);
  });
  for (const obsolete of rows.values()) obsolete.remove();
  list.hidden = !devices.length;
}

function draw(s) {
  if (displayed?.state !== s.state) controlError = "";
  if (displayed?.paired && !s.paired) {
    $("address").value = "";
    $("manual").open = false;
  }
  const promptPin = s.state === "confirm" && s.role === "join";
  const focusPin = promptPin && (displayed?.state !== "confirm" || displayed?.address !== s.address);
  if (!promptPin || focusPin) $("pin").value = "";
  displayed = s;
  const {state, role} = s;
  const addresses = s.addresses || [];
  const devices = state === "idle" ? s.devices || [] : [];
  let [label, tone, title, detail] = states[state];
  if (state === "idle") {
    if (!devices.length) label = "搜索中 · 0 台";
    if (devices.length) {
      title = "发现 " + devices.length + " 台电脑";
      detail = "选择要连接的电脑，输入对方显示的配对码。";
    } else if (!addresses.length) {
      label = "未联网";
      tone = "idle";
      title = "未找到本机局域网地址";
      detail = "请连接 Wi-Fi 或有线网络，接入后将自动搜索。";
    }
  } else if (state === "confirm" && role === "host") {
    title = s.entered ? "确认配对请求" : "收到配对请求";
    detail = s.entered
      ? "对方已输入配对码。请核对请求方的名称和地址，仅允许信任的设备。"
      : "请在发起连接的电脑上输入下方配对码。若不是你的请求，请取消。";
  } else if (state === "waiting" && role === "host") {
    title = "正在完成配对";
    detail = "连接成功后将开始共享剪贴板。";
  }
  if (state === "connected" && s.fileMode === "ready") {
    detail = "复制文字、图片或文件，即可在另一台电脑粘贴。";
  }
  const shareFiles = Boolean(s.filesEnabled);
  $("fileShare").hidden = !s.paired;
  $("toggleFiles").setAttribute("aria-checked", String(shareFiles));
  let hint = "复制即发送，每次最多 256 个文件，合计 512 MiB。";
  if (!shareFiles) hint = "文件互传已关闭，仍可共享文字和图片。";
  else if (state === "paused") hint = "共享已暂停，恢复后仅发送新复制的文件。";
  else if (state !== "connected") hint = "连接后自动发送新复制的文件。";
  else if (s.fileMode === "legacy") hint = "另一台电脑需升级到 2.1.0 或更高版本，才能互传文件。";
  else if (s.fileMode === "off") hint = "另一台电脑已关闭文件互传，请在对方的共享页开启。";
  setText($("fileHint"), hint);
  document.body.dataset.tone = tone;
  document.body.dataset.state = state;
  setText(statusLabel, label);
  setText($("title"), title);
  setText($("description"), detail);
  setText($("privacy"), state === "idle"
    ? "搜索期间，局域网中的其他设备可看到本机名称。请仅在信任的网络中使用。"
    : (state === "confirm" || state === "waiting")
      ? "配对后默认共享新复制的文字、图片和文件。可在共享页单独关闭文件互传。"
      : defaultPrivacy);
  setText($("local"), s.name ? "本机 · " + s.name : "本机");
  setText($("ips"), addresses.join("\n"));
  setText($("peer"), s.peer || "另一台电脑");
  setText($("remoteInfo"), s.address || "");
  $("local").title = [s.name, ...addresses].filter(Boolean).join(" · ");
  $("peer").title = [s.peer, s.address].filter(Boolean).join(" · ");
  showNotice();
  $("actions").hidden = state === "offline";
  $("setup").hidden = state !== "idle";
  drawDevices(devices);
  const incoming = state === "confirm" && role === "host";
  $("code").hidden = !incoming || s.entered;
  setText($("code"), incoming && !s.entered ? s.code : "");
  $("enterCode").hidden = $("connect").hidden = !promptPin;
  if (focusPin) requestAnimationFrame(() => $("pin").focus());
  $("last").hidden = state !== "connected";
  setText($("last"), s.last || "等待下一次复制");
  const allowed = {
    cancel: ["connecting", "confirm", "waiting"].includes(state), approve: incoming,
    pause: state === "connected" || state === "reconnecting",
    resume: state === "paused", forget: s.paired
  };
  for (const button of buttons) button.hidden = !allowed[button.dataset.action];
  document.querySelector('[data-action="approve"]').disabled = !s.entered;
  $("forget").hidden = !s.paired;
  if (!s.paired && $("forgetDialog").open) $("forgetDialog").close();
}

async function refresh(command) {
  if (saving) return;
  clearTimeout(timer);
  pending?.abort();
  const request = pending = new AbortController();
  const timeout = setTimeout(() => request.abort(), 6500);
  saving = Boolean(command);
  if (saving) {
    $("actions").disabled = true;
    controlError = "";
  }
  let retry = true;
  try {
    const headers = {Authorization: "Bearer " + token};
    const options = {headers, signal: request.signal, cache: "no-store", redirect: "error"};
    if (command) {
      options.method = "POST";
      headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(command);
    }
    const response = await fetch(command ? "/api/control" : "/api/state", options);
    if (response.status === 401 || response.status === 403) retry = false;
    const result = await response.json();
    // A user action supersedes any read that was in flight.
    if (pending !== request) return;
    if (response.status === 400 && command) {
      controlError = result.error || "操作失败，请稍后重试。";
      showNotice();
      if (command.action === "approve" && displayed.role === "join") {
        $("pin").value = "";
        requestAnimationFrame(() => $("pin").focus());
      }
    } else if (response.ok && Object.hasOwn(states, result.state)) {
      draw(result);
    } else {
      draw({state: "offline"});
    }
  } catch {
    if (pending === request) draw({state: "offline"});
  } finally {
    clearTimeout(timeout);
    if (pending === request) {
      saving = false;
      pending = null;
      $("actions").disabled = displayed?.state === "offline";
      if (retry && (!document.hidden || !displayed?.paired))
        timer = setTimeout(() => refresh(), document.hidden ? 3000 : 1000);
    }
  }
}

$("toggleFiles").onclick = () => {
  if (displayed?.paired) refresh({action: displayed.filesEnabled ? "files-off" : "files-on"});
};
$("help").onclick = () => $("helpDialog").showModal();
$("forget").onclick = () => $("forgetDialog").showModal();
document.querySelectorAll("[data-dismiss]").forEach(button => {
  button.onclick = () => button.closest("dialog").close();
});
$("address").oninput = () => { controlError = ""; showNotice(); };
$("join").onsubmit = event => {
  event.preventDefault();
  refresh({action: "join", address: $("address").value.trim()});
};
$("pin").oninput = () => {
  $("pin").value = $("pin").value.normalize("NFKC").replace(/\D/g, "").slice(0, 8);
  controlError = "";
  showNotice();
};
$("enterCode").onsubmit = event => {
  event.preventDefault();
  if (displayed.state === "confirm" && displayed.role === "join")
    refresh({action: "approve", code: $("pin").value});
};
for (const button of buttons) {
  button.onclick = () => {
    button.closest("dialog")?.close();
    const {action} = button.dataset;
    const command = {action};
    if (action === "approve") command.code = displayed.code;
    refresh(command);
  };
}

// History uses a separate local API and must not start LAN discovery.
if (!historyView) {
  if (token) {
    document.addEventListener("visibilitychange", () => {
      if (document.hidden && displayed?.paired) clearTimeout(timer);
      else refresh();
    });
    refresh();
  } else {
    draw({state: "offline"});
  }
}
