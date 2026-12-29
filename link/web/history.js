"use strict";

// History never calls the discovery endpoint or the browser clipboard API.
if (historyView) {
  const library = $("library"), list = $("entries"), preview = $("preview");
  const search = $("query"), stars = $("onlyStars"), pins = $("onlyPins");
  const rows = new Map();
  const serviceError = "无法读取本机历史，请从 SnipLink 菜单重新打开。";
  const isMac = /Mac/.test(navigator.platform);
  const shortcut = isMac ? "Option + Shift + V" : "Alt + Shift + V";
  let snapshot, matches, filter = "all", timer, poll, writing, notification, generation = 0;
  let commandError = "";
  let previewItem, previewURL, previewLoad;
  const date = new Intl.DateTimeFormat("zh-CN", {
    month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hour12: false
  });

  library.hidden = false;
  $("privacy").textContent = "默认按 " + shortcut + " 打开历史。复制密码前，请暂停共享并关闭记录。";
  $("help").title = "历史记录帮助";
  $("help").setAttribute("aria-label", $("help").title);
  $("help").onclick = () => {
    if (snapshot) showSettings();
    else error(serviceError);
  };

  function error(message) {
    setText($("historyError"), message || "");
    $("historyError").hidden = !message;
  }

  function notify(message) {
    clearTimeout(notification);
    setText($("feedback"), message);
    $("feedback").hidden = false;
    notification = setTimeout(() => $("feedback").hidden = true, 2700);
  }

  async function request(path, command, signal, raw = false) {
    const headers = {Authorization: "Bearer " + token};
    const options = {headers, cache: "no-store", redirect: "error", signal};
    if (command) {
      headers["Content-Type"] = "application/json";
      options.method = "POST";
      options.body = JSON.stringify(command);
    }
    const response = await fetch("/api/history" + path, options);
    if (!response.ok) {
      const body = await response.json().catch(() => ({}));
      throw new Error(body.error || serviceError);
    }
    return raw ? response : response.json();
  }

  function itemPath(item) {
    return "/item/" + encodeURIComponent(item.id);
  }

  function release(row) {
    thumbs.unobserve(row);
    row.load?.abort();
    if (row.url) URL.revokeObjectURL(row.url);
    row.remove();
  }

  // Fetch only visible thumbnails. No auth tokens or clipboard content in URLs.
  const thumbs = new IntersectionObserver(entries => {
    for (const {target: row, isIntersecting} of entries) {
      if (!isIntersecting || !row.isConnected || row.load) continue;
      thumbs.unobserve(row);
      row.load = new AbortController();
      request(itemPath(row.item) + "?thumb=1", null, row.load.signal, true)
        .then(response => response.blob()).then(blob => {
          if (!row.isConnected || document.hidden) return;
          const img = new Image();
          img.alt = "图片缩略图";
          img.src = row.url = URL.createObjectURL(blob);
          row.querySelector(".thumb").replaceChildren(img);
        }).catch(() => {}); // The image label and full preview remain available.
    }
  }, {root: list, rootMargin: "100px"});

  function source(item) {
    return [item.local ? "本机" : "收到", item.device, date.format(item.time)].filter(Boolean).join(" · ");
  }
  function buttonState(button, active, title) {
    button.setAttribute("aria-pressed", String(active));
    button.title = (active ? "取消" : "") + title;
    button.setAttribute("aria-label", button.title);
  }
  function sendState(button) {
    button.title = snapshot.connected ? "复制到本机并发送到另一台电脑" : "请先连接另一台电脑";
    button.disabled = !snapshot.connected;
  }

  function entry(item) {
    const row = $("entry").content.firstElementChild.cloneNode(true);
    const open = row.querySelector(".openPreview");
    if (item.kind === "image") {
      const thumb = row.querySelector(".thumb");
      thumb.classList.add("image");
      thumb.textContent = "图片";
      thumbs.observe(row);
    }
    open.title = "查看完整内容";
    open.onclick = () => showPreview(row.item);
    const action = (selector, fn) => row.querySelector(selector).onclick = () => fn(row.item);
    action(".favorite", it => update({action:"favorite", id:it.id, value:!it.favorite}));
    action(".pinItem", it => update({action:"pin", id:it.id, value:!it.pinned}));
    action(".copyItem", it => update({action:"copy", id:it.id}));
    action(".sendItem", it => update({action:"share", id:it.id}));
    action(".removeItem", it => confirmRemoval(it));
    return row;
  }

  function render() {
    if (!snapshot || document.hidden) return;
    const {enabled, limit, connected, items} = snapshot;
    document.body.dataset.tone = connected ? "active" : "idle";
    setText(statusLabel, connected ? "已连接" : "未连接");
    $("preferences").disabled = $("record").disabled = false;
    $("record").setAttribute("aria-checked", String(enabled));
    setText($("retention"), (enabled ? "本机加密保存" : "未记录新内容") + " · " + items.length + " / " + limit + " 条");
    const query = search.value.trim();
    const data = query ? matches?.items || [] : items;
    const filtered = data.filter(it => (filter === "all" || it.kind === filter) &&
      (stars.ariaPressed !== "true" || it.favorite) && (pins.ariaPressed !== "true" || it.pinned));
    const old = new Set(rows.keys());
    filtered.forEach((it, index) => {
      const row = rows.get(it.id) || entry(it);
      row.item = it;
      rows.set(it.id, row);
      old.delete(it.id);
      setText(row.querySelector("strong"), it.kind === "text"
        ? it.text.trim() || "空白文字" : "图片  ·  " + it.width + " × " + it.height);
      setText(row.querySelector("small"), source(it));
      buttonState(row.querySelector(".favorite"), it.favorite, "收藏");
      buttonState(row.querySelector(".pinItem"), it.pinned, "置顶");
      sendState(row.querySelector(".sendItem"));
      if (list.children[index] !== row) list.insertBefore(row, list.children[index] || null);
    });
    for (const id of old) {
      release(rows.get(id));
      rows.delete(id);
    }
    $("browse").hidden = $("libraryFoot").hidden = !items.length;
    setText($("total"), "显示 " + filtered.length + " 条 · 本机复制不会共享");
    $("historyEmpty").hidden = !!filtered.length;
    if (!filtered.length) {
      const none = items.length === 0;
      const recover = none && snapshot.needsAccess;
      setText($("emptyTitle"), !none ? "没有匹配的记录" : recover ? "原有历史等待授权" : enabled ? "等待下一次复制" : "历史记录已关闭");
      setText($("emptyText"), !none ? "试试其他关键词，或清除筛选条件。" :
        recover ? "允许后可查看已有记录，并继续记录新内容。取消授权会保留原有历史。" :
        enabled ? "从现在起，新复制或收到的文字和图片会出现在这里。" :
        "开启后，新复制或收到的文字和图片会在本机加密保存，重启后仍可查看。不会导入之前的内容。");
      $("emptyButton").hidden = none && enabled;
      setText($("emptyButton"), none ? "开启历史记录" : "清除筛选");
    }
    if (preview.open) {
      if (!items.some(item => item.id === previewItem?.id)) preview.close();
      else sendState($("previewShare"));
    }
  }

  const success = {
    enable:"已开启历史记录", disable:"已停止记录，已有内容已保留",
    limit:"已保存设置", copy:"已复制到本机，未共享", share:"已复制到本机并发送，未确认对方是否收到",
    clear:"已清空本机历史记录", delete:"已删除这条记录"
  };

  async function update(command) {
    if (writing || document.hidden || !token) return;
    clearTimeout(timer);
    poll?.abort();
    const sequence = ++generation;
    const controller = poll = new AbortController();
    const allowPrompt = command?.action === "enable" && snapshot?.needsAccess;
    const timeout = setTimeout(() => controller.abort(), command?.action === "share" || allowPrompt ? 38000 : 15000);
    writing = !!command;
    if (command) {
      library.inert = true;
      commandError = "";
      $("feedback").hidden = true;
    }
    try {
      const path = !command && snapshot ? "?version=" + snapshot.version : "";
      const next = await request(path, command, controller.signal);
      if (sequence !== generation || document.hidden) return;
      const changed = next.version !== snapshot?.version;
      const query = search.value.trim();
      const refreshRows = changed || command || next.connected !== snapshot?.connected || next.needsAccess !== snapshot?.needsAccess ||
        (matches?.query || "") !== query;
      snapshot = {...next, items: next.items || snapshot?.items || []};
      if (command && success[command.action]) notify(success[command.action]);
      if (!query) matches = null;
      else if (changed || matches?.query !== query) {
        const result = await request("", {action:"search", query}, controller.signal);
        if (sequence !== generation || document.hidden) return;
        matches = {query, items:result.items || []};
      }
      error(commandError || next.error);
      if (refreshRows) render();
    } catch (err) {
      if (sequence !== generation || document.hidden) return;
      if (snapshot && err.name === "Error") {
        commandError = err.message;
        error(commandError);
      } else offline(err.name === "Error" && err.message);
    } finally {
      clearTimeout(timeout);
      if (sequence === generation) {
        writing = false;
        library.inert = false;
        if (!document.hidden) timer = setTimeout(() => update(), 1600);
      }
    }
  }

  function resetFilters() {
    search.value = "";
    filter = "all";
    stars.ariaPressed = pins.ariaPressed = "false";
    document.querySelectorAll("[data-kind]").forEach(b => b.ariaPressed = String(b.dataset.kind === "all"));
    matches = null;
  }
  function dismissContent() {
    previewLoad?.abort();
    previewItem = null;
    if (previewURL) URL.revokeObjectURL(previewURL);
    previewURL = null;
    $("content").replaceChildren();
    setText($("previewSource"), "");
  }
  async function showPreview(item) {
    dismissContent();
    previewItem = item;
    const load = previewLoad = new AbortController();
    setText($("previewTitle"), item.kind === "text" ? "文字预览" : "图片预览");
    setText($("previewSource"), source(item));
    setText($("content"), "正在读取…");
    sendState($("previewShare"));
    preview.showModal();
    try {
      const result = await request(itemPath(item), null, load.signal, true);
      const image = item.kind === "image";
      const body = image ? await result.blob() : await result.text();
      if (load.signal.aborted || document.hidden) return;
      if (image) {
        const img = new Image();
        img.alt = "图片预览";
        img.src = previewURL = URL.createObjectURL(body);
        $("content").replaceChildren(img);
      } else setText($("content"), body);
      $("content").scrollTop = 0;
    } catch {
      if (!load.signal.aborted) setText($("content"), "无法读取预览，请重新打开。");
    }
  }
  preview.onclose = dismissContent;
  function previewAction(action) {
    const id = previewItem.id;
    preview.close();
    update({action, id});
  }
  $("previewCopy").onclick = () => previewAction("copy");
  $("previewShare").onclick = () => previewAction("share");

  function confirmRemoval(item) {
    setText($("removalTitle"), item ? "删除这条记录？" : "清空全部历史记录？");
    setText($("removalDescription"), item ? "这条记录将从本机历史中移除，无法恢复。" :
      "所有本机记录（包括已收藏和置顶的内容）都将删除，无法恢复。系统剪贴板不会清空。");
    $("deleteNow").onclick = () => {
      $("confirmRemoval").close();
      if (!item) resetFilters();
      update(item ? {action:"delete", id:item.id} : {action:"clear"});
    };
    $("confirmRemoval").showModal();
  }
  function showSettings() {
    $("limit").value = snapshot.limit;
    $("lowerLimit").hidden = true;
    $("historySettings").showModal();
  }
  $("preferences").onclick = showSettings;
  $("limit").onchange = () => $("lowerLimit").hidden = Number($("limit").value) >= snapshot.limit;
  $("saveSettings").onclick = () => {
    $("historySettings").close();
    if (Number($("limit").value) !== snapshot.limit)
      update({action:"limit", limit:Number($("limit").value)});
  };
  $("record").onclick = () => update({action:snapshot.enabled ? "disable" : "enable"});
  $("clearAll").onclick = () => confirmRemoval(null);
  $("confirmRemoval").onclose = () => $("deleteNow").onclick = null;
  $("emptyButton").onclick = () => {
    if (!snapshot.items.length) update({action:"enable"});
    else { resetFilters(); render(); }
  };
  const types = document.querySelectorAll("[data-kind]");
  for (const button of types) button.onclick = () => {
    filter = button.dataset.kind;
    types.forEach(b => b.ariaPressed = String(b === button));
    render();
  };
  for (const button of [stars, pins]) button.onclick = () => {
    button.ariaPressed = String(button.ariaPressed !== "true");
    render();
  };
  search.oninput = () => {
    clearTimeout(timer);
    timer = setTimeout(() => update(), 240);
  };

  function clearView() {
    for (const modal of document.querySelectorAll("dialog[open]")) modal.close();
    dismissContent();
    $("deleteNow").onclick = null;
    for (const row of rows.values()) release(row);
    rows.clear();
    commandError = "";
    snapshot = matches = null;
    resetFilters();
    $("preferences").disabled = $("record").disabled = true;
    $("browse").hidden = $("libraryFoot").hidden = $("historyEmpty").hidden = true;
    $("feedback").hidden = true;
    setText($("retention"), "正在读取本机记录…");
  }
  function offline(message) {
    clearView();
    setText($("retention"), "本机服务不可用");
    document.body.dataset.tone = "error";
    setText(statusLabel, "无法连接");
    error(message || serviceError);
  }

  if (token) {
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) {
        clearTimeout(timer);
        generation++;
        poll?.abort();
        writing = library.inert = false;
        clearView();
      } else update();
    });
    update();
  } else offline();
}
