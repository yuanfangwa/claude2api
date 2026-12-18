"use strict";

function esc(s) {
  return String(s ?? "").replace(
    /[&<>"]/g,
    (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c],
  );
}

function usageWindowText(account, key) {
  const window = account.usage?.windows[key];
  if (!window) return "暂无记录";
  const percent = new Intl.NumberFormat("zh-CN", {
    style: "percent",
    maximumFractionDigits: 1,
  }).format(window.utilization);
  const reset = new Date(window.resets_at * 1000);
  const time = reset.toLocaleString("zh-CN", {
    month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false,
  });
  return `已用 ${percent}\n${time} 重置${Date.now() >= reset.getTime() ? "\n已到重置时间，待更新" : ""}`;
}

function accountPlanText(plan) {
  if (plan === "") return "未查询";
  return plan === "claude_free" ? "Free" : plan;
}

function renderAccountUsage(account, key) {
  const window = account.usage?.windows[key];
  if (!window) return '<span class="account-usage-empty">暂无记录</span>';
  const percent = new Intl.NumberFormat("zh-CN", { style: "percent", maximumFractionDigits: 1 }).format(window.utilization);
  const reset = new Date(window.resets_at * 1000);
  const pending = Date.now() >= reset.getTime();
  const tone = pending ? "pending" : window.utilization >= 1 ? "full" : window.utilization >= 0.8 ? "high" : "normal";
  const time = reset.toLocaleString("zh-CN", { month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false });
  return `<div class="account-usage ${tone}">
    <div class="account-usage-head"><strong>${esc(percent)}</strong><time datetime="${reset.toISOString()}" title="${esc(`${time} 重置${pending ? "，已到重置时间，等待新对话更新用量" : ""}`)}">${pending ? "待更新" : `${esc(time)}重置`}</time></div>
    <progress max="1" value="${window.utilization}" aria-label="${key === "5h" ? "5 小时" : "7 天"}已用 ${esc(percent)}${pending ? "，已到重置时间，待更新" : ""}"></progress>
  </div>`;
}

const AUTH_TOKEN_KEY = "claude2api_credential";
const AUTH_ROLE_KEY = "claude2api_role";
let authToken = localStorage.getItem(AUTH_TOKEN_KEY) || "";
let authRole = localStorage.getItem(AUTH_ROLE_KEY) || "";

function saveAuth(token, role) {
  authToken = token;
  authRole = role;
  localStorage.setItem(AUTH_TOKEN_KEY, token);
  localStorage.setItem(AUTH_ROLE_KEY, role);
}

function clearAuth() {
  authToken = authRole = "";
  localStorage.removeItem(AUTH_TOKEN_KEY);
  localStorage.removeItem(AUTH_ROLE_KEY);
}

function initAdmin(initialPage = "overview", currentRole = "admin") {
  const adminRoot = document.querySelector(".view-admin");
  const $ = (sel) => adminRoot.querySelector(sel);

  for (const select of adminRoot.querySelectorAll("select")) {
    // 日志账号过滤下拉单独初始化：账号可能近两百个，必须保留搜索框（共用配置的
    // controlInput:null 是为短列表的无搜索样式设的），其余配置与共用一致。
    if (select.id === "logs-account-filter") {
      if (!select.tomselect) new TomSelect(select, {
        copyClassesToDropdown: false,
        onDelete: () => false,
        maxOptions: null,
        onInitialize() { this.control.setAttribute("aria-label", select.getAttribute("aria-label")); },
      });
      continue;
    }
    if (!select.tomselect) new TomSelect(select, {
      controlInput: null,
      copyClassesToDropdown: false,
      onDelete: () => false,
      // TomSelect 默认只渲染前 50 个选项（maxOptions: 50），而下面去掉了搜索框，其余选项
      // 既翻不到也搜不到：分组超过 49 个后，排在最后的新建分组就从改组下拉里消失。不设上限，
      // 长列表靠样式里的 max-height 滚动。
      maxOptions: null,
      // 弹窗体内的下拉 portal 到 body：弹窗体带 overflow-y:auto，原地展开的下拉会被
      // 裁剪到只剩一部分（改组弹窗实测）。表格页的下拉不受裁剪影响，保持原地展开。
      ...(select.closest(".modal-mask") ? { dropdownParent: "body" } : {}),
      onInitialize() { this.control.setAttribute("aria-label", select.getAttribute("aria-label")); },
    });
  }

  let ACCOUNTS = [];

let filterStatus = "all";
let searchKw = "";
let sortKey = "";
let sortDir = "desc";
let curPage = 1;
let pageSize = 10;

const CONFIG_FIELDS = [
  "proxy",
  "blocked_regions",
  "retry_count",
  "max_chat_history_length",
  "chat_delete",
  "detailed_api_log",
  "status_check_interval_seconds",
  "remove_invalid_account",
];

const CONFIG_DEFAULTS = {
  retry_count: 0,
  max_chat_history_length: 12000,
  chat_delete: true,
  detailed_api_log: false,
  status_check_interval_seconds: 21600,
  remove_invalid_account: false,
};

async function api(path, method = "GET", body = null, stream = false) {
  const opt = { method, headers: {} };
  if (authToken) opt.headers.Authorization = "Bearer " + authToken;
  if (body) {
    opt.headers["Content-Type"] = "application/json";
    opt.body = JSON.stringify(body);
  }
  const res = await fetch(path, opt);
  if (res.status === 401) {
    clearAuth();
    window.location.href = "/";
    throw new Error("未登录");
  }
  if (stream && res.ok) return res;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    // 响应体随错误带给调用方：个别失败会附带结构化信息（如同步失败时逐订阅的原因）。
    const err = new Error(data.error || `HTTP ${res.status}`);
    err.data = data;
    throw err;
  }
  return data;
}

let msgTimer = null;

function showMsg(text, kind = "") {
  const el = $("#msg");
  if (msgTimer) {
    clearTimeout(msgTimer);
    msgTimer = null;
  }
  el.textContent = text;
  el.className = "msg" + (kind ? " " + kind : "");
  if (!text) {
    el.classList.add("hidden");
    return;
  }

  msgTimer = setTimeout(
    () => {
      el.classList.add("hidden");
      msgTimer = null;
    },
    kind === "err" ? 4500 : 3000,
  );
}

function confirmDialog(body, { title = "确认操作", okText = "确认删除" } = {}) {
  return new Promise((resolve) => {
    const mask = $("#confirm-mask");
    $("#confirm-title").textContent = title;
    $("#confirm-body").textContent = body;
    $("#confirm-ok").textContent = okText;
    mask.classList.remove("hidden");

    const cleanup = (result) => {
      mask.classList.add("hidden");
      $("#confirm-ok").removeEventListener("click", onOk);
      $("#confirm-cancel").removeEventListener("click", onCancel);
      mask.removeEventListener("click", onMask);
      document.removeEventListener("keydown", onKey);
      resolve(result);
    };
    const onOk = () => cleanup(true);
    const onCancel = () => cleanup(false);
    const onMask = (e) => {
      if (e.target === mask) cleanup(false);
    };
    const onKey = (e) => {
      if (e.key === "Escape") cleanup(false);
      else if (e.key === "Enter") cleanup(true);
    };

    $("#confirm-ok").addEventListener("click", onOk);
    $("#confirm-cancel").addEventListener("click", onCancel);
    mask.addEventListener("click", onMask);
    document.addEventListener("keydown", onKey);
    $("#confirm-ok").focus();
  });
}

function statusOf(a) {
  return a.status || "unknown";
}

function statusCounts() {
  const c = {
    all: ACCOUNTS.length,
    active: 0,
    expired: 0,
    error: 0,
    unknown: 0,
  };
  for (const a of ACCOUNTS) {
    const st = statusOf(a);
    if (c[st] === undefined) c.unknown++;
    else if (st !== "all") c[st]++;
  }
  return c;
}

function renderStats() {
  const c = statusCounts();
  $("#stats").innerHTML =
    `<span>账号 <b>${c.all}</b></span>` +
    `<span>正常 <b>${c.active}</b></span>` +
    `<span>失效 <b>${c.expired}</b></span>` +
    `<span>错误 <b>${c.error}</b></span>`;

  for (const k of ["all", "active", "expired", "error", "unknown"]) {
    const el = $("#cnt-" + k);
    if (el) el.textContent = c[k];
  }
}

function statusBadge(status) {
  status = status || "unknown";
  const label =
    {
      active: "正常",
      expired: "已失效",
      error: "错误",
      unknown: "未查询",
    }[status] || status;
  return `<span class="badge ${status}">${esc(label)}</span>`;
}

// 有失败原因可展示的账号：仅错误/已失效状态带原因（后端归类后的短句，不含代理地址等敏感信息）。
function failureReasonOf(a) {
  const status = statusOf(a);
  return (status === "error" || status === "expired") && a.last_error ? a.last_error : "";
}

// 状态列：徽章下方直接显示最近一次失败原因，全文在 title 与详情弹窗里。
function statusCell(a) {
  const reason = failureReasonOf(a);
  if (!reason) return statusBadge(a.status);
  const tone = statusOf(a) === "expired" ? " warn" : "";
  return `${statusBadge(a.status)}<div class="status-reason${tone}" title="${esc(reason)}">${esc(reason)}</div>`;
}

// 表格操作下拉：渲染与开合逻辑供账号表、分组表共用（事件在各表格的委托里分发）。
// 打开的菜单 portal 到 body 用 fixed 定位——表格滚动容器带 overflow，会把挂在单元格里的
// 绝对定位菜单整体裁剪（靠下的行展开必然被截断）。菜单节点用 data-owner 记住来源 toggle，
// 事件委托按 toggle 所在行分发，行为与原地渲染完全一致。
function actionsDropdown(items) {
  // 菜单项序列化进 toggle 的 data-items。属性用单引号包裹：JSON 里的双引号由 esc 转义，
  // 单引号在此补转义（esc 不处理），保证属性值不会提前截断。
  const payload = esc(JSON.stringify(items.map((it) => ({ action: it.action, label: it.label, danger: !!it.danger })))).replace(/'/g, "&#39;");
  return `<div class="actions-menu">
    <button type="button" class="btn-sm actions-toggle" aria-haspopup="menu" aria-expanded="false" data-items='${payload}'>操作<span class="actions-caret" aria-hidden="true"></span></button>
  </div>`;
}

function closeAllActionsMenus() {
  for (const list of document.querySelectorAll(".actions-list[data-owner]")) {
    list.remove();
  }
  document
    .querySelectorAll('.actions-toggle[data-owner-id]')
    .forEach((toggle) => {
      toggle.removeAttribute("data-owner-id");
      toggle.setAttribute("aria-expanded", "false");
    });
}

function openActionsMenu(toggle) {
  closeAllActionsMenus();
  let items;
  try {
    items = JSON.parse(toggle.dataset.items || "[]");
  } catch {
    return;
  }
  const list = document.createElement("div");
  list.className = "actions-list";
  list.setAttribute("role", "menu");
  // 来源标记：菜单项点击时据此找回 toggle 所在行；toggle 自身也带同一编号。
  const ownerId = String(++actionsMenuOwnerSeq);
  list.dataset.owner = ownerId;
  toggle.dataset.ownerId = ownerId;
  list.innerHTML = items
    .map(
      (it) =>
        `<button type="button" class="actions-item${it.danger ? " danger" : ""}" role="menuitem" data-action="${esc(it.action)}">${esc(it.label)}</button>`,
    )
    .join("");
  document.body.appendChild(list);
  positionActionsMenu(list, toggle);
  toggle.setAttribute("aria-expanded", "true");
  // 焦点进入菜单：键盘用户从第一项开始，Tab 在各项间移动。
  const first = list.querySelector(".actions-item");
  if (first) first.focus();
}

// 把 portal 菜单贴到 toggle 旁：默认向下展开，视口下方放不下则向上；水平按 toggle 右缘对齐
// 并 clamp 在视口内。在插入 DOM 后测量，菜单尺寸不硬编码。
function positionActionsMenu(list, toggle) {
  const rect = toggle.getBoundingClientRect();
  const menuRect = list.getBoundingClientRect();
  const margin = 8;
  const gap = 4;
  const below = rect.bottom + gap + menuRect.height;
  if (below <= window.innerHeight - margin) {
    list.style.top = `${Math.round(rect.bottom + gap)}px`;
    list.style.bottom = "";
  } else {
    list.style.bottom = `${Math.max(margin, Math.round(window.innerHeight - rect.top + gap))}px`;
    list.style.top = "";
  }
  const left = Math.min(
    Math.max(margin, Math.round(rect.right - menuRect.width)),
    window.innerWidth - menuRect.width - margin,
  );
  list.style.left = `${Math.max(margin, left)}px`;
}

function toggleActionsMenu(toggle) {
  const isOpen = toggle.getAttribute("aria-expanded") === "true";
  if (isOpen) closeAllActionsMenus();
  else openActionsMenu(toggle);
}

function fmtTime(t) {
  if (!t) return "";
  const d = new Date(t),
    pad = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

function fmtSurvived(t) {
  if (!t) return "—";
  const ms = Date.parse(t);
  if (isNaN(ms)) return "—";
  let sec = Math.floor((Date.now() - ms) / 1000);
  if (sec < 0) sec = 0;
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d} 天 ${h} 小时`;
  if (h > 0) return `${h} 小时 ${m} 分钟`;
  if (m > 0) return `${m} 分钟`;
  return `${sec} 秒`;
}

// 排序键：无记录返回 null（无论升降序恒排最后）；窗口已到重置时间按 0 计（待更新 = 实际已空闲）。
function usageSortValue(account, key) {
  const window = account.usage?.windows?.[key];
  if (!window || typeof window.utilization !== "number") return null;
  if (Date.now() >= (window.resets_at || 0) * 1000) return 0;
  return window.utilization;
}

function filteredAccounts() {
  const kw = searchKw.trim().toLowerCase();
  const rows = ACCOUNTS.filter((a) => {
    if (filterStatus !== "all" && statusOf(a) !== filterStatus) return false;
    if (kw) {
      const hay = String(a.email || "").toLowerCase();
      if (!hay.includes(kw)) return false;
    }
    return true;
  });
  if (!sortKey) return rows;
  const dir = sortDir === "asc" ? 1 : -1;
  return rows.sort((a, b) => {
    const va = usageSortValue(a, sortKey);
    const vb = usageSortValue(b, sortKey);
    if (va === null || vb === null) {
      if (va === vb) return 0;
      return va === null ? 1 : -1;
    }
    return (va - vb) * dir;
  });
}

// 批量改组是"错误账号换出口"的入口：只在"错误"页签且有账号时出现。
function updateBatchGroupButton(rows) {
  $("#btn-batch-group").classList.toggle("hidden", filterStatus !== "error" || !rows.length);
}

function renderTable() {
  // 表格重渲染会移除 toggle，portal 菜单不收会变成孤儿。
  closeAllActionsMenus();
  const body = $("#acc-body");
  const rows = filteredAccounts();
  updateBatchGroupButton(rows);

  if (!ACCOUNTS.length) {
    body.innerHTML = `<tr><td colspan="11" class="empty">暂无账号</td></tr>`;
    $("#pager").innerHTML = "";
    return;
  }
  if (!rows.length) {
    body.innerHTML = `<tr><td colspan="11" class="empty">没有符合条件的账号</td></tr>`;
    $("#pager").innerHTML = "";
    return;
  }

  const totalPages = Math.max(1, Math.ceil(rows.length / pageSize));
  if (curPage > totalPages) curPage = totalPages;
  const start = (curPage - 1) * pageSize;
  const pageRows = rows.slice(start, start + pageSize);

  body.innerHTML = pageRows
    .map((a, i) => `<tr data-email="${esc(a.email)}">
      <td>${start + i + 1}</td>
      <td class="mono">${esc(a.email)}</td>
      <td>${statusCell(a)}</td>
      <td><span class="account-plan" title="${esc(a.subscription_plan)}">${esc(accountPlanText(a.subscription_plan))}</span></td>
      <td>${accountGroupCell(a)}</td>
      <td class="account-usage-cell" title="${esc(a.usage_updated_at ? `记录于 ${fmtTime(a.usage_updated_at)}` : "")}">${renderAccountUsage(a, "5h")}</td>
      <td class="account-usage-cell" title="${esc(a.usage_updated_at ? `记录于 ${fmtTime(a.usage_updated_at)}` : "")}">${renderAccountUsage(a, "7d")}</td>
      <td class="mono">${esc(fmtTime(a.created_at) || "—")}</td>
      <td>${esc(fmtSurvived(a.created_at))}</td>
      <td class="mono">${esc(fmtTime(a.updated_at) || "—")}</td>
      <td>${actionsDropdown([
        { action: "refresh", label: "刷新" },
        { action: "detail", label: "详情" },
        { action: "group-assign", label: "改组" },
        { action: "del", label: "删除", danger: true },
      ])}</td>
    </tr>`)
    .join("");

  renderPager(rows.length, totalPages);
}

function renderPager(total, totalPages) {
  const pager = $("#pager");
  if (totalPages <= 1) {
    pager.innerHTML = `<span class="pager-info">共 ${total} 条</span>`;
    return;
  }
  const btn = (label, page, disabled, active) =>
    `<button class="page-btn${active ? " active" : ""}" data-page="${page}"${disabled ? " disabled" : ""}>${label}</button>`;

  const pages = [];
  const add = (p) => {
    if (!pages.includes(p) && p >= 1 && p <= totalPages) pages.push(p);
  };
  add(1);
  add(2);
  for (let p = curPage - 1; p <= curPage + 1; p++) add(p);
  add(totalPages - 1);
  add(totalPages);
  pages.sort((a, b) => a - b);

  let html = btn("上一页", curPage - 1, curPage === 1, false);
  let prev = 0;
  for (const p of pages) {
    if (prev && p - prev > 1) html += `<span class="page-gap">…</span>`;
    html += btn(p, p, false, p === curPage);
    prev = p;
  }
  html += btn("下一页", curPage + 1, curPage === totalPages, false);
  html += `<span class="pager-info">共 ${total} 条 · ${curPage}/${totalPages} 页</span>`;
  pager.innerHTML = html;
}

function rerender() {
  renderStats();
  renderTable();
}

async function loadAccounts() {
  try {
    const data = await api("/api/accounts");
    ACCOUNTS = data.accounts || [];
    rerender();
  } catch (e) {
    showMsg("加载账号失败: " + e.message, "err");
  }
}

async function fetchModels() {
  const res = await fetch("/v1/models", {
    headers: {
      Authorization: "Bearer " + authToken,
    },
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error?.message || `HTTP ${res.status}`);
  return data.data || [];
}

function modelNames(models) {
  return [...new Set(models.map((m) => m.id).filter(Boolean))];
}

async function loadAccountModels() {
  const box = $("#account-models");
  box.textContent = "加载中…";
  try {
    const names = modelNames(await fetchModels());
    box.innerHTML = names.length
      ? names
          .map(
            (name) =>
              `<button type="button" class="model-pill model-icon-label" data-model="${esc(name)}">${esc(name)}</button>`,
          )
          .join("")
      : '<span class="model-empty">暂无套餐可用模型，请先刷新账号</span>';
  } catch (e) {
    box.innerHTML = `<span class="model-error">加载失败：${esc(e.message)}</span>`;
  }
}

function refreshAccountsPage() {
  loadAccounts();
  loadAccountModels();
  // 组映射到位后重渲染，确保"分组"列徽章使用最新组名与启用状态。
  loadProxyGroups().then(renderTable);
}

function setProgress(id, completed, total, text = `${completed}/${total}`) {
  const box = $(id);
  box.classList.remove("hidden");
  box.querySelector("progress").max = total;
  box.querySelector("progress").value = completed;
  box.querySelector(".task-progress-text").textContent = text;
}

// importFailedKeys 是本次导入失败条目对应的 key（按 SSE index 从发送前的切分数组取回），
// 供「填回输入框」重试。IMPORT_KEY_SEPARATORS 必须与后端 strings.Fields 的空白集合逐码点
// 等价（web/import_keys_test.go 钉住这一契约）；发送体用 keys.join("\n")，后端再切分
// 必然得到同一列表，index 才能对回同一行。
const IMPORT_KEY_SEPARATORS = /[\t\n\v\f\r \u0085\u00A0\u1680\u2000-\u200A\u2028\u2029\u202F\u205F\u3000]+/u;
let importFailedKeys = [];

// resetImportFailures 清空失败区并把相关按钮恢复初始态。
function resetImportFailures() {
  importFailedKeys = [];
  $("#import-failures").classList.add("hidden");
  $("#import-failures-list").textContent = "";
  $("#btn-import-refill").classList.add("hidden");
  $("#import-failures-hint").classList.add("hidden");
}

// appendImportFailureRow 实时追加一条失败明细：有邮箱「邮箱 — 原因」，
// 无邮箱（key 查询失败）「第 N 个 sessionKey — 原因」。内容不可信，一律 textContent。
function appendImportFailureRow(result) {
  const row = document.createElement("div");
  row.className = "import-failure-row";
  const who = document.createElement("span");
  who.className = "import-failure-who";
  who.textContent = result.email || `第 ${Number(result.index) + 1} 个 sessionKey`;
  const why = document.createElement("span");
  why.className = "batch-group-from";
  why.textContent = result.error || "";
  row.append(who, why);
  $("#import-failures-list").appendChild(row);
}

async function importAccounts() {
  const text = $("#import-keys").value;
  if (!text.trim()) return showMsg("请输入 sessionKey", "err");
  const btn = $("#btn-import-submit");
  btn.disabled = true;
  // 与后端 strings.Fields 对齐（见 IMPORT_KEY_SEPARATORS 注释）；发送切好的列表，
  // 后端按同样集合再切，两侧不可能分叉。
  const keys = [...new Set(text.split(IMPORT_KEY_SEPARATORS).filter(Boolean))];
  resetImportFailures();
  try {
    const r = await api("/api/accounts/import", "POST", { session_keys: keys.join("\n"), proxy_group_id: Number($("#import-proxy-group").value) || 0 }, true);
    const reader = r.body.getReader(), decoder = new TextDecoder();
    let buffer = "", result;
    while (true) {
      const { value, done } = await reader.read();
      buffer += decoder.decode(value, { stream: !done });
      const events = buffer.split("\n\n");
      buffer = events.pop();
      for (const event of events) {
        const line = event.split("\n").find((line) => line.startsWith("data:"));
        if (!line) continue;
        result = JSON.parse(line.slice(5));
        btn.textContent = result.done ? "导入完成" : "导入中…";
        setProgress("#import-progress", result.completed ?? result.total, result.total, `成功 ${result.imported}，失败 ${result.failed}`);
        // 失败明细实时追加；index 对得上的 key 记下来供回填。
        if (result.error) {
          const idx = Number(result.index);
          if (Number.isInteger(idx) && idx >= 0 && idx < keys.length) importFailedKeys.push(keys[idx]);
          appendImportFailureRow(result);
        }
      }
      if (done) break;
    }
    if (result.failed > 0) {
      // 有失败：留在弹窗里看明细，输入框保留原 key，可一键把失败的填回去重试。
      $("#import-failures-summary").textContent = `失败 ${result.failed}/${result.total}`;
      $("#import-failures").classList.remove("hidden");
      if (importFailedKeys.length) $("#btn-import-refill").classList.remove("hidden");
      if (result.failed === result.total) $("#import-failures-hint").classList.remove("hidden");
      // 账号列表可能有成功的部分，照常刷新（弹窗留着不妨碍背后刷新）。
      await loadAccounts();
      loadProxyGroups().then(renderTable);
      showMsg(`导入完成：成功 ${result.imported}，失败 ${result.failed}`, "err");
    } else {
      $("#import-keys").value = "";
      $("#import-mask").classList.add("hidden");
      await loadAccounts();
      loadProxyGroups().then(renderTable);
      showMsg(`导入完成：成功 ${result.imported}，失败 ${result.failed}`, result.failed ? "err" : "ok");
    }
  } catch (e) {
    showMsg("导入失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
    btn.textContent = "开始导入";
  }
}

// runImportRefill 把失败条目的 key 替换进输入框（每行一个），清掉失败区，方便改完重试。
function runImportRefill() {
  if (!importFailedKeys.length) return;
  const keys = importFailedKeys.slice();
  $("#import-keys").value = keys.join("\n");
  resetImportFailures();
  showMsg(`已把 ${keys.length} 个失败的 sessionKey 填回输入框`, "ok");
}

// 逐个刷新一批账号并按结局归类：正常 / 已移除 / 已跳过 / 失败（按原因计数）。
// 单个账号的请求失败不影响其余账号。原始错误全文只进后端日志，这里只拿到归类后的原因。
async function refreshAccounts(emails, onProgress) {
  const tally = { ok: 0, removed: 0, skipped: 0, failed: new Map() };
  let completed = 0;
  await Promise.allSettled(
    emails.map(async (email) => {
      try {
        const r = await api("/api/accounts/refresh", "POST", { email });
        // 只要刷新后仍是错误/已失效就算失败；早于"记录原因"功能的历史账号没有原因，记为未知。
        const failedReason = r.account && (r.account.status === "error" || r.account.status === "expired") ? r.account.last_error || "未知原因" : "";
        if (r.removed) tally.removed += 1;
        else if (r.skipped) tally.skipped += 1;
        else if (failedReason) tally.failed.set(failedReason, (tally.failed.get(failedReason) || 0) + 1);
        else tally.ok += 1;
      } catch (e) {
        const reason = e.message || "请求失败";
        tally.failed.set(reason, (tally.failed.get(reason) || 0) + 1);
      } finally {
        if (onProgress) onProgress((completed += 1), emails.length);
      }
    }),
  );
  return tally;
}

function failedCount(tally) {
  let n = 0;
  for (const count of tally.failed.values()) n += count;
  return n;
}

// 刷新汇总，如"正常 30，失败 6（连接被中断 4 个、出口超时 2 个），移除 1，跳过 1"：
// 除"正常"外只列非零项，失败按原因从多到少排。
function refreshSummary(tally) {
  const parts = [`正常 ${tally.ok}`];
  if (tally.failed.size) {
    const reasons = [...tally.failed]
      .sort((x, y) => y[1] - x[1])
      .map(([reason, n]) => `${reason} ${n} 个`)
      .join("、");
    parts.push(`失败 ${failedCount(tally)}（${reasons}）`);
  }
  if (tally.removed) parts.push(`移除 ${tally.removed}`);
  if (tally.skipped) parts.push(`跳过 ${tally.skipped}`);
  return parts.join("，");
}

// 单账号刷新的提示：按结局如实反馈（此前失败也提示"已更新"）。
function singleRefreshResult(email, tally) {
  if (tally.removed) return [`已移除 ${email}（会话失效）`, "ok"];
  if (tally.skipped) return [`已跳过 ${email}：出口分组受限`, "ok"];
  if (tally.failed.size) {
    const reason = [...tally.failed.keys()][0];
    return [`刷新失败：${email}，原因：${reason}`, "err"];
  }
  return [`已更新 ${email}`, "ok"];
}

async function refreshAccount(email, button) {
  button.disabled = true;
  button.textContent = "刷新中…";
  try {
    const tally = await refreshAccounts([email]);
    await loadAccounts();
    const [msg, kind] = singleRefreshResult(email, tally);
    showMsg(msg, kind);
  } catch (e) {
    showMsg("刷新失败: " + e.message, "err");
  } finally {
    button.disabled = false;
    button.textContent = "刷新";
  }
}

async function refreshAllAccounts() {
  const btn = $("#btn-refresh-all"), emails = ACCOUNTS.map((a) => a.email);
  if (!emails.length) return showMsg("当前没有可刷新的账号", "ok");
  btn.disabled = true;
  btn.textContent = "刷新中…";
  setProgress("#refresh-all-progress", 0, emails.length);
  try {
    const tally = await refreshAccounts(emails, (done, total) => setProgress("#refresh-all-progress", done, total));
    const failed = failedCount(tally);
    setProgress("#refresh-all-progress", emails.length, emails.length, failed ? `完成，失败 ${failed}` : "刷新完成");
    await loadAccounts();
    showMsg(`刷新完成：${refreshSummary(tally)}`, failed ? "err" : "ok");
  } catch (e) {
    showMsg("一键刷新失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
    btn.textContent = "一键刷新";
  }
}

async function deleteOne(email) {
  const ok = await confirmDialog(`确认删除账号 ${email} ？`, {
    title: "删除账号",
  });
  if (!ok) return;
  try {
    await api("/api/delete", "POST", { email });
    await loadAccounts();
    showMsg(`已删除 ${email}`, "ok");
  } catch (e) {
    showMsg("删除失败: " + e.message, "err");
  }
}

async function deleteExpired() {
  const n = statusCounts().expired;
  if (!n) {
    showMsg("当前没有失效账号", "ok");
    return;
  }
  const ok = await confirmDialog(
    `确认删除全部 ${n} 个失效账号？此操作不可撤销。`,
    { title: "一键删除失效账号" },
  );
  if (!ok) return;
  const btn = $("#btn-del-expired");
  btn.disabled = true;
  try {
    const data = await api("/api/delete-expired", "POST", {});
    await loadAccounts();
    showMsg(`已删除 ${data.removed} 个失效账号`, "ok");
  } catch (e) {
    showMsg("删除失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

async function openDetail(email) {
  const a = ACCOUNTS.find((x) => x.email === email);
  if (!a) return;
  const rows = [
    ["邮箱", a.email],
    [
      "状态",
      { active: "正常", expired: "已失效", error: "错误", unknown: "未查询" }[
        a.status || "unknown"
      ] || a.status,
    ],
  ];
  if (failureReasonOf(a)) rows.push(["失败原因", failureReasonOf(a)]);
  rows.push(
    ["组织 UUID", a.org_uuid || "—"],
    ["套餐", accountPlanText(a.subscription_plan)],
    ["出口分组", accountGroupLabel(a)],
    ["套餐可用模型", a.models?.length ? a.models.map((model) => model.id).join("、") : "请刷新账号"],
    ["模型记录时间", a.models_updated_at ? fmtTime(a.models_updated_at) : "暂无记录"],
    ["5 小时用量", usageWindowText(a, "5h")],
    ["7 天用量", usageWindowText(a, "7d")],
    ["用量记录时间", a.usage_updated_at ? fmtTime(a.usage_updated_at) : "暂无记录"],
    ["创建时间", fmtTime(a.created_at) || "—"],
    ["已存活", fmtSurvived(a.created_at)],
    ["更新时间", fmtTime(a.updated_at) || "—"],
  );
  try {
    const query = new URLSearchParams({ account: email, days: 0, group: "model", offset: 0, limit: 10, timezone_offset: new Date().getTimezoneOffset() });
    const { usage } = await api(`/api/usage?${query}`);
    const stats = usage.summary;
    rows.push(["累计对话", stats.requests.toLocaleString("zh-CN")], ["输入 Token（估算）", stats.input_tokens.toLocaleString("zh-CN")], ["回答与工具（估算）", stats.output_tokens.toLocaleString("zh-CN")], ["可见思考（估算）", stats.thinking_tokens.toLocaleString("zh-CN")], ["缓存用量", "未提供"]);
  } catch (error) {
    rows.push(["累计用量", `读取失败：${error.message}`]);
  }

  const info = rows
    .map(
      ([k, v]) =>
        `<div class="dl-row"><span class="dl-key">${esc(k)}</span><span class="dl-val mono usage-window${k === "套餐可用模型" ? " model-list" : ""}">${k === "套餐可用模型" && a.models?.length ? a.models.map((model) => `<span class="model-pill model-icon-label">${esc(model.id)}</span>`).join("") : esc(v)}</span></div>`,
    )
    .join("");

  $("#detail-title").textContent = "账号详情";
  $("#detail-body").innerHTML = `<div class="detail-info">${info}</div>`;
  $("#detail-mask").classList.remove("hidden");
}

function closeDetail() {
  $("#detail-mask").classList.add("hidden");
}

async function loadConfig() {
  try {
    const data = await api("/api/config");
    const c = data.config || {};
    for (const k of CONFIG_FIELDS) {
      const el = $("#cfg-" + k);
      if (!el) continue;
      const value = String(c[k] ?? CONFIG_DEFAULTS[k] ?? "");
      if (el.tagName === "SELECT") el.tomselect.setValue(value, true);
      else el.value = value;
    }
  } catch (e) {
    showMsg("加载配置失败: " + e.message, "err");
  }
}

async function saveConfig() {
  const patch = {};
  for (const k of CONFIG_FIELDS) {
    const el = $("#cfg-" + k);
    if (el) patch[k] = el.value;
  }
  const btn = $("#btn-cfg-save");
  btn.disabled = true;
  try {
    await api("/api/config", "POST", patch);
    showMsg("设置已保存，即时生效", "ok");
    await loadConfig();
  } catch (e) {
    showMsg("保存设置失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

let chatHistory = [];
let chatImages = [];

function renderMarkdown(value) {
  let s = esc(value || "");
  s = s.replace(
    /```([\w-]*)\n?([\s\S]*?)```/g,
    (_, lang, code) => `<pre class="md-code"><code>${code}</code></pre>`,
  );
  s = s.replace(/`([^`]+)`/g, "<code>$1</code>");
  s = s.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
  s = s.replace(
    /\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g,
    '<a href="$2" target="_blank" rel="noreferrer">$1</a>',
  );
  return s.replace(/\n/g, "<br>");
}

function renderChat() {
  const box = $("#chat-messages");
  if (!chatHistory.length) {
    box.innerHTML = '<div class="chat-empty">开始一段新的对话吧</div>';
    return;
  }
  box.innerHTML = chatHistory
    .map((m) => {
      const content = Array.isArray(m.content)
        ? m.content
        : [{ type: "text", text: m.content }];
      const text = content
        .filter((x) => x.type === "text")
        .map((x) => renderMarkdown(x.text))
        .join("\n");
      const imgs = content
        .filter((x) => x.type === "image_url")
        .map(
          (x) =>
            `<img class="chat-image" src="${x.image_url.url}" alt="上传的图片">`,
        )
        .join("");
      const isUser = m.role === "user";
      return `<div class="chat-row ${isUser ? "user" : "assistant"}">
      <div class="chat-avatar">${isUser ? "你" : '<img src="/static/claude.svg" alt="Claude">'}</div>
      <div class="chat-bubble">${imgs}${text ? `<div class="chat-text">${text}</div>` : ""}</div>
    </div>`;
    })
    .join("");
  box.scrollTop = box.scrollHeight;
}

async function loadChatModels() {
  const select = $("#test-model");
  try {
    if (!select.tomselect) new TomSelect(select, {
      maxItems: 1,
      valueField: "id",
      labelField: "id",
      searchField: "id",
      placeholder: "选择模型",
      onInitialize() { this.control_input.setAttribute("aria-label", "选择模型"); },
      render: {
        item: (model, escape) => `<div class="model-icon-label" title="${escape(model.id)}"><span>${escape(model.id)}</span></div>`,
        option: (model, escape) => `<div class="model-icon-label" title="${escape(model.id)}"><span>${escape(model.id)}</span></div>`,
        no_results: () => '<div class="no-results">没有匹配的模型</div>',
      },
    });
    const picker = select.tomselect;
    const previous = picker.getValue();
    picker.disable();
    const names = modelNames(await fetchModels());
    picker.clear();
    picker.clearOptions();
    picker.addOptions(names.map((id) => ({ id })));
    picker.settings.placeholder = names.length ? "选择模型" : "暂无可用模型";
    if (names.length) {
      picker.setValue(names.includes(previous) ? previous : names[0]);
      picker.enable();
    }
    picker.inputState();
  } catch (e) {
    select.value = "";
    select.placeholder = "加载失败";
    if (select.tomselect) {
      select.tomselect.clear();
      select.tomselect.settings.placeholder = "加载失败";
      select.tomselect.inputState();
    }
    showMsg("加载模型失败: " + e.message, "err");
  }
}

async function readChatImages(files) {
  for (const file of files) {
    const data = await new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result);
      reader.onerror = reject;
      reader.readAsDataURL(file);
    });
    chatImages.push({ name: file.name, url: data });
  }
  $("#chat-attachments").innerHTML = chatImages
    .map(
      (x, i) =>
        `<span class="chat-attachment"><img src="${x.url}" alt=""><button type="button" data-index="${i}">×</button></span>`,
    )
    .join("");
}

async function sendTestChat() {
  const model = $("#test-model").value;
  if (!model) return showMsg("请先选择可用模型", "err");
  const key = authToken;
  const message = $("#test-message").value.trim();
  if (!message) {
    showMsg("请输入测试消息", "err");
    return;
  }
  const btn = $("#btn-test-send");
  const hint = $("#test-hint");
  btn.disabled = true;
  hint.textContent = "请求中…";
  const content = [
    { type: "text", text: message },
    ...chatImages.map((x) => ({
      type: "image_url",
      image_url: { url: x.url },
    })),
  ];
  chatHistory.push({ role: "user", content });
  chatHistory.push({ role: "assistant", content: "" });
  $("#test-message").value = "";
  chatImages = [];
  $("#chat-attachments").innerHTML = "";
  renderChat();
  const started = performance.now();
  try {
    const res = await fetch("/v1/chat/completions", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: "Bearer " + key,
      },
      body: JSON.stringify({
        model,
        stream: true,
        messages: chatHistory.slice(0, -1),
      }),
    });
    if (!res.ok) {
      const data = await res.json().catch(() => ({}));
      throw new Error(data.error?.message || `HTTP ${res.status}`);
    }
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    while (true) {
      const { value, done } = await reader.read();
      buffer += decoder.decode(value || new Uint8Array(), { stream: !done });
      const events = buffer.split("\n\n");
      buffer = events.pop() || "";
      for (const event of events) {
        const line = event.split("\n").find((x) => x.startsWith("data: "));
        if (!line) continue;
        const raw = line.slice(6).trim();
        if (raw === "[DONE]") continue;
        const data = JSON.parse(raw);
        const delta = data.choices?.[0]?.delta?.content || "";
        chatHistory[chatHistory.length - 1].content += delta;
        renderChat();
      }
      if (done) break;
    }
    hint.textContent = `耗时 ${Math.round(performance.now() - started)} ms`;
  } catch (e) {
    chatHistory[chatHistory.length - 1].content = "请求失败：" + e.message;
    renderChat();
    hint.textContent = "";
  } finally {
    btn.disabled = false;
  }
}

function switchPage(name) {
  if (currentRole !== "admin" && name !== "pool") return;
  document
    .querySelectorAll(".nav-item")
    .forEach((b) => b.classList.toggle("active", b.dataset.page === (name === "log-detail" ? "logs" : name)));
  document
    .querySelectorAll(".page")
    .forEach((p) => p.classList.toggle("hidden", p.id !== "page-" + name));
  if (name === "api") $("#api-base").textContent = window.location.origin;
  if (name === "chat") loadChatModels();
  if (name === "accounts") refreshAccountsPage();
  if (name === "overview") overview.load();
  if (name === "pool") pool.load();
  if (name === "system") loadConfig();
  if (name === "keys") refreshKeysPage();
  if (name === "proxies") refreshProxiesPage();
  if (name === "logs") { fillLogAccountFilter(); loadLogs(); }
}

// 日志账号过滤下拉填充：select 在 initAdmin 时已被 TomSelect 接管，需走其 options API
// （照 fillGroupSelect 先例）。每次切页刷新——新调用会带来新账号；已移除账号的历史日志仍列出。
async function fillLogAccountFilter() {
  const select = document.querySelector(".view-admin #logs-account-filter");
  if (!select) return;
  let accounts = [];
  try {
    const data = await api("/api/logs/accounts");
    accounts = data.accounts || [];
  } catch (e) {
    return; // 拉取失败保留下拉现状，不打断日志页加载
  }
  const options = [{ value: "", text: "全部账号" }];
  for (const a of accounts) {
    options.push({ value: a.account, text: `${a.account} (${a.count})` });
  }
  const target = logsAccount;
  if (select.tomselect) {
    const ts = select.tomselect;
    ts.clearOptions();
    ts.addOptions(options);
    ts.setValue(target, true);
  } else {
    select.innerHTML = options.map((o) => `<option value="${esc(o.value)}">${esc(o.text)}</option>`).join("");
    select.value = target;
  }
}

let KEYS = [];
let editingKeyId = null;

function knownSubscriptionPlans() {
  const counts = new Map();
  for (const a of ACCOUNTS) {
    const plan = (a.subscription_plan || "").trim();
    if (!plan) continue;
    counts.set(plan, (counts.get(plan) || 0) + 1);
  }
  return counts;
}

function createScopeEditor(panelEl, tabsEl) {
  let scopeType = "all";
  let selectedAccounts = new Set();
  let selectedPlans = new Set();
  let accountSearch = "";

  function syncTabs() {
    tabsEl.querySelectorAll(".scope-mode-btn").forEach((btn) => {
      const active = btn.dataset.scope === scopeType;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-checked", String(active));
    });
  }

  function render() {
    if (scopeType === "all") {
      panelEl.classList.add("hidden");
      panelEl.innerHTML = "";
      return;
    }
    panelEl.classList.remove("hidden");

    if (scopeType === "accounts") {
      const kw = accountSearch.trim().toLowerCase();
      const accountMap = new Map(ACCOUNTS.map((a) => [a.email, a]));
      const allItems = [
        ...ACCOUNTS.map((a) => ({
          email: a.email,
          plan: a.subscription_plan || "",
          status: statusOf(a),
          missing: false,
        })),
        ...[...selectedAccounts]
          .filter((email) => !accountMap.has(email))
          .map((email) => ({ email, plan: "", status: "missing", missing: true })),
      ];
      const filtered = allItems.filter((item) => {
        if (!kw) return true;
        return (
          item.email.toLowerCase().includes(kw) ||
          item.plan.toLowerCase().includes(kw) ||
          accountPlanText(item.plan).toLowerCase().includes(kw)
        );
      });

      panelEl.innerHTML = `
        <div class="scope-panel-head">
          <div class="scope-panel-title">选择允许使用的账号（可多选，调用时在选中账号内轮询）</div>
          <div class="scope-panel-meta">
            <span class="scope-count">已选 ${selectedAccounts.size} 个</span>
            <button type="button" class="btn-sm act-scope-select-all">全选当前</button>
            <button type="button" class="btn-sm act-scope-clear">清空</button>
          </div>
        </div>
        <input type="search" class="inp scope-search" placeholder="搜索邮箱或订阅套餐…" value="${esc(accountSearch)}" />
        <div class="scope-account-list">
          ${
            filtered.length
              ? filtered
                  .map(
                    (item) => `
                <label class="scope-account-item${selectedAccounts.has(item.email) ? " selected" : ""}">
                  <input type="checkbox" class="scope-account-cb" value="${esc(item.email)}" ${selectedAccounts.has(item.email) ? "checked" : ""} />
                  <span class="mono scope-account-email">${esc(item.email)}</span>
                  <span class="scope-account-tags">
                    ${item.missing ? '<span class="badge expired">已移除</span>' : `${statusBadge(item.status)}<span class="account-plan" title="${esc(item.plan)}">${esc(accountPlanText(item.plan))}</span>`}
                  </span>
                </label>`,
                  )
                  .join("")
              : `<div class="scope-empty">${ACCOUNTS.length ? "没有匹配的账号" : "暂无账号，请先导入账号"}</div>`
          }
        </div>
      `;
      return;
    }

    if (scopeType === "plans") {
      const planCounts = knownSubscriptionPlans();
      const plans = [...new Set([...planCounts.keys(), ...selectedPlans])].sort();
      panelEl.innerHTML = `
        <div class="scope-panel-head">
          <div class="scope-panel-title">选择订阅套餐范围（请求时自动在所选订阅的可用账号间轮询）</div>
          <div class="scope-panel-meta">
            <span class="scope-count">已选 ${selectedPlans.size} 个套餐</span>
            <button type="button" class="btn-sm act-scope-clear">清空</button>
          </div>
        </div>
        <div class="scope-plan-list">
          ${
            plans.length
              ? plans
                  .map((plan) => {
                    const cnt = planCounts.get(plan) || 0;
                    const checked = selectedPlans.has(plan);
                    return `
                      <label class="scope-plan-pill${checked ? " selected" : ""}" title="${esc(plan)}">
                        <input type="checkbox" class="scope-plan-cb" value="${esc(plan)}" ${checked ? "checked" : ""} />
                        <span>${esc(accountPlanText(plan))}</span>
                        <small>${cnt} 个账号</small>
                      </label>`;
                  })
                  .join("")
              : '<div class="scope-empty">当前账号尚未查询到订阅套餐，可先刷新账号或在下方手动输入套餐名</div>'
          }
        </div>
        <div class="scope-plan-custom">
          <input type="text" class="inp scope-plan-input" placeholder="手动添加套餐标识，如 claude_pro、claude_max_5x" />
          <button type="button" class="btn-sm act-scope-add-plan">添加套餐</button>
        </div>
      `;
    }
  }

  tabsEl.addEventListener("click", (e) => {
    const btn = e.target.closest(".scope-mode-btn");
    if (!btn) return;
    scopeType = btn.dataset.scope || "all";
    syncTabs();
    render();
  });

  panelEl.addEventListener("input", (e) => {
    if (e.target.classList.contains("scope-search")) {
      const pos = e.target.selectionStart;
      accountSearch = e.target.value;
      render();
      const input = panelEl.querySelector(".scope-search");
      if (input) {
        input.focus();
        input.setSelectionRange(pos, pos);
      }
    }
  });

  panelEl.addEventListener("change", (e) => {
    if (e.target.classList.contains("scope-account-cb")) {
      if (e.target.checked) selectedAccounts.add(e.target.value);
      else selectedAccounts.delete(e.target.value);
      render();
    } else if (e.target.classList.contains("scope-plan-cb")) {
      if (e.target.checked) selectedPlans.add(e.target.value);
      else selectedPlans.delete(e.target.value);
      render();
    }
  });

  panelEl.addEventListener("click", (e) => {
    if (e.target.classList.contains("act-scope-select-all")) {
      panelEl.querySelectorAll(".scope-account-cb").forEach((cb) => {
        selectedAccounts.add(cb.value);
      });
      render();
    } else if (e.target.classList.contains("act-scope-clear")) {
      if (scopeType === "accounts") selectedAccounts.clear();
      else if (scopeType === "plans") selectedPlans.clear();
      render();
    } else if (e.target.classList.contains("act-scope-add-plan")) {
      const input = panelEl.querySelector(".scope-plan-input");
      const val = (input?.value || "").trim();
      if (!val) return;
      selectedPlans.add(val);
      render();
    }
  });

  panelEl.addEventListener("keydown", (e) => {
    if (e.target.classList.contains("scope-plan-input") && e.key === "Enter") {
      e.preventDefault();
      const val = e.target.value.trim();
      if (!val) return;
      selectedPlans.add(val);
      render();
    }
  });

  return {
    getValue() {
      return {
        scope_type: scopeType,
        scope_accounts: scopeType === "accounts" ? [...selectedAccounts] : [],
        scope_plans: scopeType === "plans" ? [...selectedPlans] : [],
      };
    },
    setValue({ scope_type = "all", scope_accounts = [], scope_plans = [] } = {}) {
      scopeType = scope_type || "all";
      selectedAccounts = new Set(scope_accounts || []);
      selectedPlans = new Set(scope_plans || []);
      accountSearch = "";
      syncTabs();
      render();
    },
    render,
  };
}

const keyModalScope = createScopeEditor($("#key-edit-scope-panel"), $("#key-scope-tabs"));

function renderKeyScopeCell(k) {
  const type = k.scope_type || "all";
  if (type === "accounts") {
    const list = k.scope_accounts || [];
    const preview = list.slice(0, 2).join("、") + (list.length > 2 ? ` 等 ${list.length} 个` : "");
    return `<div class="key-scope-cell" title="${esc(list.join("\n"))}">
      <span class="scope-badge accounts">指定账号 · ${list.length}</span>
      ${preview ? `<span class="scope-summary mono">${esc(preview)}</span>` : ""}
    </div>`;
  }
  if (type === "plans") {
    const plans = k.scope_plans || [];
    return `<div class="key-scope-cell" title="${esc(plans.join(", "))}">
      <span class="scope-badge plans">订阅轮询</span>
      <span class="scope-plan-tags">${plans.map((p) => `<span class="account-plan" title="${esc(p)}">${esc(accountPlanText(p))}</span>`).join("")}</span>
    </div>`;
  }
  return '<div class="key-scope-cell"><span class="scope-badge all">全部账号</span></div>';
}

async function refreshKeysPage() {
  await Promise.all([loadAccounts(), loadKeys()]);
  if (!$("#key-edit-mask").classList.contains("hidden")) keyModalScope.render();
}

async function loadKeys() {
  const body = $("#keys-body");
  try {
    const data = await api("/api/keys");
    KEYS = data.keys || [];
    if (!KEYS.length) {
      body.innerHTML = `<tr><td colspan="6" class="empty">暂无密钥</td></tr>`;
      return;
    }
    body.innerHTML = KEYS
      .map(
        (k, i) => `
      <tr data-id="${k.id}">
        <td>${i + 1}</td>
        <td>${esc(k.name || "—")}</td>
        <td><div class="key-cell"><span class="k">${esc(k.key)}</span>
          <button class="btn-sm act-copy">复制</button></div></td>
        <td>${renderKeyScopeCell(k)}</td>
        <td class="mono">${esc(fmtTime(k.created_at) || "—")}</td>
        <td>
          <button class="btn-sm act-key-edit">编辑</button>
          <button class="btn-sm btn-danger act-key-del">删除</button>
        </td>
      </tr>`,
      )
      .join("");
  } catch (e) {
    body.innerHTML = `<tr><td colspan="6" class="empty">加载失败：${esc(e.message)}</td></tr>`;
  }
}

function openCreateKey() {
  editingKeyId = null;
  $("#key-modal-title").textContent = "新建密钥";
  $("#key-modal-value-label").textContent = "自定义密钥";
  const valInput = $("#key-edit-value");
  valInput.value = "";
  valInput.readOnly = false;
  valInput.placeholder = "自定义密钥，留空则随机生成";
  $("#key-edit-name").value = "";
  $("#btn-key-edit-save").textContent = "创建密钥";
  keyModalScope.setValue({ scope_type: "all", scope_accounts: [], scope_plans: [] });
  $("#key-edit-mask").classList.remove("hidden");
  $("#key-edit-name").focus();
}

function openEditKey(id) {
  const k = KEYS.find((x) => String(x.id) === String(id));
  if (!k) return;
  editingKeyId = k.id;
  $("#key-modal-title").textContent = "编辑密钥";
  $("#key-modal-value-label").textContent = "密钥";
  const valInput = $("#key-edit-value");
  valInput.value = k.key || "";
  valInput.readOnly = true;
  valInput.placeholder = "";
  $("#key-edit-name").value = k.name || "";
  $("#btn-key-edit-save").textContent = "保存";
  keyModalScope.setValue({
    scope_type: k.scope_type || "all",
    scope_accounts: k.scope_accounts || [],
    scope_plans: k.scope_plans || [],
  });
  $("#key-edit-mask").classList.remove("hidden");
  $("#key-edit-name").focus();
}

function closeEditKey() {
  editingKeyId = null;
  $("#key-edit-mask").classList.add("hidden");
}

async function saveKeyModal() {
  const name = $("#key-edit-name").value.trim();
  const scope = keyModalScope.getValue();
  if (scope.scope_type === "accounts" && !scope.scope_accounts.length) {
    return showMsg("请至少选择一个账号", "err");
  }
  if (scope.scope_type === "plans" && !scope.scope_plans.length) {
    return showMsg("请至少选择一个订阅套餐", "err");
  }
  const btn = $("#btn-key-edit-save");
  btn.disabled = true;
  try {
    if (editingKeyId === null) {
      const value = $("#key-edit-value").value.trim();
      await api("/api/keys", "POST", { name, key: value, ...scope });
      closeEditKey();
      await loadKeys();
      showMsg("密钥已创建", "ok");
    } else {
      await api("/api/keys/update", "POST", { id: editingKeyId, name, ...scope });
      closeEditKey();
      await loadKeys();
      showMsg("密钥已更新", "ok");
    }
  } catch (e) {
    showMsg((editingKeyId === null ? "创建密钥失败: " : "更新密钥失败: ") + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

async function deleteKey(id) {
  const ok = await confirmDialog(
    "确认删除该密钥？删除后使用它的用户将无法访问号池。",
    { title: "删除密钥" },
  );
  if (!ok) return;
  try {
    await api("/api/keys/delete", "POST", { id: Number(id) });
    await loadKeys();
    showMsg("密钥已删除", "ok");
  } catch (e) {
    showMsg("删除密钥失败: " + e.message, "err");
  }
}

let PROXY_GROUPS = [];
let editingGroupId = null;
let groupAssignEmail = null;

async function loadProxyGroups() {
  try {
    const data = await api("/api/proxy-groups");
    PROXY_GROUPS = data.groups || [];
  } catch (e) {
    showMsg("加载分组失败: " + e.message, "err");
  }
  return PROXY_GROUPS;
}

function groupById(id) {
  return PROXY_GROUPS.find((g) => g.id === id) || null;
}

function accountGroupLabel(a) {
  const gid = a.proxy_group_id || 0;
  if (!gid) return "全局";
  return (groupById(gid) || {}).name || `#${gid}`;
}

function accountGroupCell(a) {
  const gid = a.proxy_group_id || 0;
  if (!gid) return '<span class="account-plan">全局</span>';
  const g = groupById(gid);
  if (!g) return `<span class="account-plan" title="#${esc(gid)}">未知分组</span>`;
  const label = g.enabled ? g.name : `${g.name}（已停用）`;
  return `<span class="account-plan${g.enabled ? "" : " account-plan-disabled"}" title="${esc(label)}">${esc(label)}</span>`;
}

// 组下拉统一填充：select 在 initAdmin 时已被 TomSelect 接管，需走其 options API。
// 受限组不可选（后端也会拒绝绑定），仅展示供识别。
function fillGroupSelect(select, { value = 0, globalLabel = "全局（不分组）", withDisabledSuffix = false } = {}) {
  const options = [{ value: "0", text: globalLabel }];
  for (const g of PROXY_GROUPS) {
    let text = withDisabledSuffix && !g.enabled ? `${g.name}（已停用）` : g.name;
    if (g.blocked) text += "（受限）";
    options.push({ value: String(g.id), text, disabled: !!g.blocked });
  }
  const target = String(value);
  const hasTarget = options.some((o) => o.value === target);
  if (select.tomselect) {
    const ts = select.tomselect;
    ts.clearOptions();
    ts.addOptions(options);
    ts.setValue(hasTarget ? target : "0", true);
  } else {
    select.innerHTML = options.map((o) => `<option value="${o.value}"${o.disabled ? " disabled" : ""}>${esc(o.text)}</option>`).join("");
    select.value = hasTarget ? target : "0";
  }
}

async function refreshProxiesPage() {
  // 组列表、配置与托管状态（含订阅列表）并行加载。
  await Promise.all([loadProxyGroups(), loadConfig(), loadMihomoStatus()]);
  renderProxyGroups();
}

// groupSel 是分组表当前勾选的分组 ID 集合；跨渲染保持，渲染前先剔除已不存在的组。
const groupSel = new Set();

// 同步分组表勾选状态：全选框三态与批量删除按钮的显隐/计数。
function updateGroupBatchState() {
  const inputs = [...document.querySelectorAll("#proxy-groups-body .group-check")];
  const chosen = inputs.filter((input) => input.checked).length;
  const all = $("#proxy-groups-check-all");
  all.checked = inputs.length > 0 && chosen === inputs.length;
  all.indeterminate = chosen > 0 && chosen < inputs.length;
  const btn = $("#btn-group-batch-delete");
  btn.classList.toggle("hidden", groupSel.size === 0);
  btn.textContent = groupSel.size ? `批量删除（${groupSel.size}）` : "批量删除";
}

function renderProxyGroups() {
  // 表格重渲染会移除 toggle，portal 菜单不收会变成孤儿。
  closeAllActionsMenus();
  // 对账：别处的删除可能已让勾选的组消失，残留 ID 不再渲染为勾选。
  for (const id of groupSel) {
    if (!PROXY_GROUPS.some((g) => g.id === id)) groupSel.delete(id);
  }
  const body = $("#proxy-groups-body");
  if (!PROXY_GROUPS.length) {
    body.innerHTML = `<tr><td colspan="9" class="empty">暂无分组</td></tr>`;
    updateGroupBatchState();
    return;
  }
  body.innerHTML = PROXY_GROUPS
    .map(
      (g, i) => `
    <tr data-id="${g.id}">
      <td class="col-check"><input type="checkbox" class="group-check" data-id="${g.id}"${groupSel.has(g.id) ? " checked" : ""} /></td>
      <td>${i + 1}</td>
      <td>${esc(g.name)}${g.mihomo ? ' <span class="badge mihomo">托管</span>' : ""}</td>
      <td>${groupAliveDot(g)}<span class="group-url mono" title="${esc(g.proxy_url_masked)}">${esc(g.proxy_url_masked || "—")}</span></td>
      <td>${groupRegionCell(g)}</td>
      <td>${g.account_count ?? 0}</td>
      <td>${groupStatusCell(g)}</td>
      <td>${esc(groupNoteText(g))}</td>
      <td>${actionsDropdown([
        { action: "check", label: "检测" },
        { action: "edit", label: "编辑" },
        { action: "del", label: "删除", danger: true },
      ])}</td>
    </tr>`,
    )
    .join("");
  updateGroupBatchState();
}

// 批量删除勾选的分组：一次确认，后端逐组走单删事务（账号回全局出口）。
async function runGroupBatchDelete() {
  const ids = [...groupSel];
  if (!ids.length) return;
  const chosen = PROXY_GROUPS.filter((g) => groupSel.has(g.id));
  const names = chosen.map((g) => g.name);
  const shown = names.slice(0, 5).join("、") + (names.length > 5 ? ` 等 ${names.length} 个分组` : "");
  const accounts = chosen.reduce((sum, g) => sum + (g.account_count ?? 0), 0);
  const ok = await confirmDialog(
    `将删除选中的 ${ids.length} 个分组：${shown}。组内共 ${accounts} 个账号将解绑回全局出口。`,
    { title: "批量删除分组", okText: "确认删除" },
  );
  if (!ok) return;
  try {
    const res = await api("/api/proxy-groups/batch-delete", "POST", { ids });
    groupSel.clear();
    await Promise.all([refreshProxiesPage(), loadAccounts()]);
    renderTable();
    showMsg(`已删除 ${res.deleted} 个分组，${res.accounts_reset} 个账号回到全局代理`, "ok");
  } catch (e) {
    showMsg("批量删除分组失败: " + e.message, "err");
  }
}

// 出口连通性指示点：反映"经该组代理能否真的连到外网"（最近一次出口探测的结果）。
// 不用本地端口拨号——死节点的本地端口照样监听，亮绿点会误导。
function groupAliveDot(g) {
  if (!g.enabled || g.blocked) return "";
  if (g.probe_ok) {
    const latency = g.probe_latency_ms ? ` · ${g.probe_latency_ms}ms` : "";
    return `<span class="alive-dot on" title="出口连通${latency} · ${esc(fmtTime(g.probe_at))}"></span>`;
  }
  // 只有真的探测失败过才画"不通"；从未探测过的不亮点（没检测过 ≠ 不通）。
  if (!g.region && !g.probe_at) return "";
  return '<span class="alive-dot off" title="最近一次检测：出口不通"></span>';
}

function groupRegionCell(g) {
  if (!g.region) return '<span class="region-empty" title="尚未检测">—</span>';
  const label = g.region_label ? `${g.region} ${g.region_label}` : g.region;
  // 受限原因不在状态列内联展示（撑宽主因），警示点与徽章 title 承载完整原因。
  const warn = g.blocked
    ? `<span class="region-warn" title="${esc(g.blocked_reason || "")}">!</span>`
    : "";
  return `${warn}<span class="badge${g.blocked ? " error" : ""}" title="${esc(g.blocked_reason || "")}">${esc(label)}</span>`;
}

function groupStatusCell(g) {
  if (g.blocked) {
    // 订阅已删的托管组是永久孤儿，与「节点暂离」（节点回归即自动复活）区分开。
    const label = g.mihomo && g.subscription_exists === false ? "订阅已删除" : "受限";
    return `<span class="badge error" title="${esc(g.blocked_reason || "")}">${label}</span>`;
  }
  return `<span class="badge ${g.enabled ? "active" : "unknown"}">${g.enabled ? "启用" : "停用"}</span>`;
}

function groupNoteText(g) {
  const note = g.note || "";
  // 托管组 note 以 "mihomo:" 前缀标记身份，界面只展示节点名。
  if (g.mihomo && note.startsWith("mihomo:")) return note.slice(7) || "—";
  return note || "—";
}

let MIHOMO = null;
let SUBSCRIPTIONS = [];
// 订阅表单正在编辑的订阅 ID；null 表示处于"添加订阅"状态。
let editingSubId = null;

async function loadMihomoStatus() {
  try {
    const [status, list] = await Promise.all([api("/api/mihomo/status"), api("/api/subscriptions")]);
    MIHOMO = status;
    SUBSCRIPTIONS = list.subscriptions || [];
  } catch (e) {
    MIHOMO = null;
  }
  renderMihomoStatus();
}

function renderMihomoStatus() {
  const state = $("#mihomo-state");
  const sub = $("#mihomo-subscription");
  const port = $("#mihomo-port");
  if (!MIHOMO) {
    state.textContent = "读取失败";
    state.className = "badge error";
    sub.textContent = "—";
    port.textContent = "";
    return;
  }
  state.textContent = MIHOMO.running ? "运行中" : "已停止";
  state.className = `badge ${MIHOMO.running ? "active" : "unknown"}`;
  sub.textContent = MIHOMO.configured ? `${MIHOMO.subscriptions} 个订阅` : "尚未添加订阅";
  port.textContent = MIHOMO.port_start ? `端口起点 ${MIHOMO.port_start}` : "";
  renderSubscriptions();
}

// subscriptionLabel 是提示文案里对订阅的称呼：有名字用名字；没名字用脱敏地址——
// 界面不展示订阅 ID，地址才是用户能在列表里对上的东西。
function subscriptionLabel(s) {
  if (s.name) return `订阅「${s.name}」`;
  return s.url_masked ? `未命名订阅（${s.url_masked}）` : "未命名订阅";
}

function renderSubscriptions() {
  const body = $("#subscription-body");
  if (!SUBSCRIPTIONS.length) {
    body.innerHTML = `<tr><td colspan="5" class="empty">还没有订阅：在下方添加机场的 clash 订阅链接</td></tr>`;
    return;
  }
  // 订阅名与地址来自用户输入，不可信：一律转义。
  body.innerHTML = SUBSCRIPTIONS.map(
    (s) => `<tr>
      <td>${esc(s.name || "（未命名）")}</td>
      <td class="mono">${esc(s.url_masked)}</td>
      <td>${s.nodes ? `${s.nodes} 个` : "—"}</td>
      <td>${s.synced_at ? esc(fmtTime(s.synced_at)) : "尚未同步"}</td>
      <td class="sub-actions">
        <button class="btn-link" data-sub-edit="${Number(s.id)}">编辑</button>
        <button class="btn-link sub-delete" data-sub-delete="${Number(s.id)}">删除</button>
      </td>
    </tr>`,
  ).join("");
}

// 订阅表单在"添加"与"编辑"之间复用：编辑时带入名称，地址只显示脱敏值。
function renderSubscriptionForm() {
  const editing = SUBSCRIPTIONS.find((s) => s.id === editingSubId) || null;
  if (!editing) editingSubId = null;
  $("#sub-name").value = editing ? editing.name : "";
  $("#sub-url").value = editing ? editing.url_masked : "";
  $("#btn-subscription-save").textContent = editing ? "保存修改" : "添加订阅";
  $("#btn-subscription-cancel").classList.toggle("hidden", !editing);
  $("#sub-form-hint").textContent = editing
    ? "地址保持脱敏值或留空 = 不修改；填入明文新地址才会更新，旧地址的缓存会一并清掉。改名会同步到它名下自动命名的分组。"
    : "给订阅起名后，它的节点分组会以「订阅名 · 节点名」命名；不起名则直接用节点名。订阅地址含 token，保存后只显示脱敏值。";
}

async function saveSubscription() {
  const btn = $("#btn-subscription-save");
  const adding = editingSubId === null;
  const name = $("#sub-name").value.trim();
  const url = $("#sub-url").value.trim();
  btn.disabled = true;
  try {
    if (adding) {
      if (!url) {
        showMsg("请填写订阅地址", "err");
        return;
      }
      const data = await api("/api/subscriptions/create", "POST", { name, url });
      showMsg(`已添加${subscriptionLabel(data.subscription)}，点击“同步订阅”并入它的节点`, "ok");
    } else {
      // 后端按脱敏语义处理地址：回传脱敏串或空串 = 不修改。
      await api("/api/subscriptions/update", "POST", { id: editingSubId, name, url });
      showMsg("订阅已更新", "ok");
    }
    editingSubId = null;
    // 改名会带动分组名，订阅列表与分组列表一起刷新。
    await Promise.all([loadMihomoStatus(), loadProxyGroups()]);
    renderProxyGroups();
    renderSubscriptionForm();
  } catch (e) {
    showMsg((adding ? "添加订阅失败: " : "保存订阅失败: ") + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

function cancelSubscriptionEdit() {
  editingSubId = null;
  renderSubscriptionForm();
}

// ---- 删除订阅弹窗 ----
// 列出该订阅名下的托管分组，让「连组删除」与「立即同步」在同一次确认里完成；
// 两个都不勾就是旧行为：分组保留并标记受限，账号绑定不动。
let subDeleteId = null;
let subDeleteAffected = [];

async function deleteSubscription(id) {
  const target = SUBSCRIPTIONS.find((s) => s.id === id);
  if (!target) return;
  // 组缓存要新鲜：subscription_id 是判断归属的唯一依据，过期缓存会漏列受影响的组。
  await loadProxyGroups();
  subDeleteId = id;
  subDeleteAffected = PROXY_GROUPS.filter((g) => g.mihomo && Number(g.subscription_id) === Number(id));
  $("#sub-delete-intro").textContent = `确认删除${subscriptionLabel(target)}？`;
  $("#sub-delete-groups").innerHTML = subDeleteAffected.length
    ? subDeleteAffected
        .map(
          (g) =>
            `<div class="sub-delete-row"><span class="batch-group-email" title="${esc(g.name)}">${esc(g.name)}</span><span class="batch-group-from">${g.account_count ?? 0} 个账号</span></div>`,
        )
        .join("")
    : `<div class="sub-delete-row"><span class="batch-group-from">该订阅名下没有托管分组</span></div>`;
  const cascade = $("#sub-delete-cascade");
  cascade.checked = subDeleteAffected.length > 0;
  cascade.disabled = subDeleteAffected.length === 0;
  // 最后一个订阅删完必然无订阅可同步（后端直接报"请先添加订阅"），把勾选禁掉免得必失败。
  const sync = $("#sub-delete-sync");
  sync.checked = SUBSCRIPTIONS.length > 1;
  sync.disabled = SUBSCRIPTIONS.length <= 1;
  updateSubDeleteWarn();
  $("#sub-delete-mask").classList.remove("hidden");
}

function closeSubDeleteModal() {
  subDeleteId = null;
  subDeleteAffected = [];
  $("#sub-delete-mask").classList.add("hidden");
}

// 连组删除勾选联动后果提示：删与留各自一句话讲清。
function updateSubDeleteWarn() {
  const warn = $("#sub-delete-warn");
  if ($("#sub-delete-cascade").checked && subDeleteAffected.length) {
    const accounts = subDeleteAffected.reduce((sum, g) => sum + (g.account_count ?? 0), 0);
    warn.textContent = `将连带删除 ${subDeleteAffected.length} 个托管分组${accounts ? `，${accounts} 个账号回到全局代理` : ""}。`;
  } else if (subDeleteAffected.length) {
    warn.textContent = "它的托管分组会保留并标记受限，账号绑定不变。";
  } else {
    warn.textContent = "";
  }
}

async function runSubDelete() {
  const id = subDeleteId;
  if (id === null) return;
  const cascade = $("#sub-delete-cascade").checked;
  const shouldSync = $("#sub-delete-sync").checked;
  const btn = $("#btn-sub-delete-run");
  btn.disabled = true;
  btn.textContent = "删除中…";
  try {
    const data = await api("/api/subscriptions/delete", "POST", { id, delete_groups: cascade });
    closeSubDeleteModal();
    if (editingSubId === id) editingSubId = null;
    const msg = cascade
      ? `已删除订阅，连带删除 ${data.deleted_groups} 个分组${data.accounts_reset ? `，${data.accounts_reset} 个账号回到全局代理` : ""}`
      : data.marked > 0
        ? `已删除订阅，它的 ${data.marked} 个托管分组已标记受限`
        : "已删除订阅";
    if (shouldSync) {
      showMsg(msg, "ok");
      // syncMihomo 内部已处理失败提示（失败时它不刷新视图）；删除不回滚。
      await syncMihomo();
    } else {
      showMsg(msg, "ok");
    }
    // 无论同步成败都要刷新：订阅列表、分组表与账号表都可能变了。
    // 不能只靠 syncMihomo 的成功路径——同步失败（最后一个订阅、409、全部拉取失败）时
    // 界面会残留已删的订阅与分组，编辑态表单也不复位。
    await Promise.all([loadMihomoStatus(), loadProxyGroups(), loadAccounts()]);
    renderProxyGroups();
    renderSubscriptionForm();
    renderTable();
  } catch (e) {
    showMsg("删除订阅失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
    btn.textContent = "确认删除";
  }
}

// subscriptionIssueLines 把一个订阅的同步结局转成需要提示的问题；一切正常时没有内容。
function subscriptionIssueLines(s) {
  const label = subscriptionLabel(s);
  if (s.error && s.cached) return [`${label}拉取失败，沿用上次的 ${s.nodes} 个节点：${s.error}`];
  if (s.error) return [`${label}拉取失败，本次未并入它的节点：${s.error}`];
  return s.skipped > 0 ? [`${label}有 ${s.skipped} 个节点无法被 mihomo 加载，已跳过`] : [];
}

function refreshProxyGroupsView() {
  loadProxyGroups().then(renderProxyGroups);
}

let regionRefreshTimers = [];

// mihomo 拉起后后端会在约 5 秒后自动实测一轮地区，稍后两次刷新让结果出现在列表里。
function scheduleRegionRefresh() {
  for (const t of regionRefreshTimers) clearTimeout(t);
  regionRefreshTimers = [
    setTimeout(refreshProxyGroupsView, 6000),
    setTimeout(refreshProxyGroupsView, 15000),
  ];
}

// renderSyncWarnings 把同步后需要留意的问题逐行写进面板的提示框；没有问题就收起。
// 订阅名、节点名与错误信息都不可信：一律走 textContent。
function renderSyncWarnings(lines) {
  const warnBox = $("#mihomo-warning");
  warnBox.textContent = "";
  lines.forEach((line, i) => {
    if (i > 0) warnBox.appendChild(document.createElement("br"));
    warnBox.appendChild(document.createTextNode(line));
  });
  warnBox.classList.toggle("hidden", lines.length === 0);
}

async function syncMihomo() {
  const btn = $("#btn-mihomo-sync");
  btn.disabled = true;
  btn.textContent = "同步中…";
  $("#mihomo-warning").classList.add("hidden");
  try {
    const data = await api("/api/mihomo/sync", "POST", {});
    const stats = data.stats || {};
    let msg = `同步完成：共 ${data.nodes} 个节点，新增 ${stats.created ?? 0}，更新 ${stats.updated ?? 0}，禁用 ${stats.disabled ?? 0}`;
    if (stats.blocked > 0) msg += `，受限 ${stats.blocked}`;
    const skipped = data.skipped || [];
    if (skipped.length > 0) msg += `，跳过 ${skipped.length} 个无法加载的节点`;
    showMsg(msg, "ok");
    // 启动失败、逐订阅的问题（拉取失败沿用上次节点 / 本次未并入 / 有节点被剔除）与被剔除的
    // 节点清单可并存，各占一行。
    renderSyncWarnings([
      ...(data.warning ? [`分组已同步但 mihomo 启动失败：${data.warning}`] : []),
      ...(data.subscriptions || []).flatMap(subscriptionIssueLines),
      ...(skipped.length ? [`以下节点无法被 mihomo 加载，已跳过（其余节点正常）：${skipped.join("、")}`] : []),
    ]);
    await Promise.all([loadMihomoStatus(), loadProxyGroups(), loadConfig()]);
    renderProxyGroups();
    renderSubscriptionForm();
    if (data.started) {
      scheduleRegionRefresh();
      setTimeout(() => showMsg("出口地区检测将在数秒后自动完成", "ok"), 3300);
    }
  } catch (e) {
    showMsg("同步订阅失败: " + e.message, "err");
    // 全部订阅都没拿到节点时，响应里带着每个订阅各自的失败原因：在面板里逐条列出——
    // 简讯一闪而过，多条原因读不完。其余失败没有附带信息，提示框保持收起。
    renderSyncWarnings(((e.data && e.data.subscriptions) || []).flatMap(subscriptionIssueLines));
  } finally {
    btn.disabled = false;
    btn.textContent = "同步订阅";
  }
}

async function checkRegion() {
  const btn = $("#btn-region-check");
  btn.disabled = true;
  btn.textContent = "检测中…";
  try {
    // 单次探测最长 10 秒、5 并发，失败的出口当轮再试一次：整轮可能持续几十秒，期间不要重复提交。
    const data = await api("/api/proxy-groups/check-region", "POST", {});
    // 探测失败但此前识别过的组沿用上次结果（kept）。机场成片抖动时失败数会偏大，把这一点说明白。
    let msg = `检测完成：识别 ${data.detected} 个出口，受限 ${data.blocked}，失败 ${data.failed}`;
    if (data.skipped > 0) msg += `，跳过 ${data.skipped}`;
    if (data.kept > 0) msg += `，其中 ${data.kept} 个沿用上次结果`;
    showMsg(msg, "ok");
    await refreshProxyGroupsView();
  } catch (e) {
    // 409（已有检测在跑）等场景直接展示后端错误。
    showMsg(e.message, "err");
  } finally {
    btn.disabled = false;
    btn.textContent = "检测出口地区";
  }
}

// 单独检测一个分组的出口地区与连通性。与全量检测互斥（同时进行时后端返回 409）。
// 单次探测最长 10 秒、失败当轮再试一次，最长约 20 秒。
async function checkGroupRegion(id) {
  const g = PROXY_GROUPS.find((x) => String(x.id) === String(id));
  const name = g ? g.name : "分组";
  showMsg(`正在检测「${name}」的出口…`, "ok");
  try {
    const r = await api("/api/proxy-groups/check-one", "POST", { id: Number(id) });
    await refreshProxyGroupsView();
    showMsg(singleCheckMessage(name, r), r.ok ? "ok" : "err");
  } catch (e) {
    // 404（分组已删除）、409（已有检测在跑）等直接展示后端错误。
    showMsg(e.message, "err");
  }
}

// 把单组检测结果拼成一句人话：通不通、出口在哪、多久；受限时说明原因。
function singleCheckMessage(name, r) {
  const where = r.region_label ? `${r.region} ${r.region_label}` : r.region;
  if (!r.ok) {
    const kept = where ? `（保留上次结果：${where}）` : "";
    return `「${name}」出口不通：${r.error || "未知原因"}${kept}`;
  }
  const latency = r.latency_ms ? `，耗时 ${r.latency_ms}ms` : "";
  if (r.reason) return `「${name}」出口连通：${where}${latency}。受限：${r.reason}`;
  return `「${name}」出口连通：${where}${latency}`;
}

async function saveBlockedRegions() {
  const btn = $("#btn-blocked-regions-save");
  btn.disabled = true;
  try {
    // 只提交禁用地区字段（config 为按 key 的 patch）。
    await api("/api/config", "POST", { blocked_regions: $("#cfg-blocked_regions").value.trim() });
    showMsg("禁用地区已保存", "ok");
    await loadConfig();
  } catch (e) {
    showMsg("保存禁用地区失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

async function stopMihomo() {
  const ok = await confirmDialog("确认停止内置 mihomo？托管分组的代理将不可用，直至再次同步。", {
    title: "停止机场托管",
    okText: "确认停止",
  });
  if (!ok) return;
  try {
    await api("/api/mihomo/stop", "POST", {});
    showMsg("已停止机场托管", "ok");
    await loadMihomoStatus();
  } catch (e) {
    showMsg("停止机场托管失败: " + e.message, "err");
  }
}

function openProxyGroupModal(g) {
  editingGroupId = g ? g.id : null;
  $("#proxy-group-modal-title").textContent = g ? "编辑分组" : "新建分组";
  $("#proxy-group-name").value = g ? g.name : "";
  // 编辑模式代理地址必须留空：提交空串 = 后端保持原 URL 不变（避免回传脱敏串写坏凭证）。
  $("#proxy-group-url").value = "";
  $("#proxy-group-note").value = g ? g.note : "";
  $("#proxy-group-enabled").checked = g ? !!g.enabled : true;
  $("#proxy-group-url-hint").classList.toggle("hidden", !g);
  // 托管组的备注（节点名）由同步订阅维护，后端也拒绝改写，界面只读展示。
  const managed = !!(g && g.mihomo);
  $("#proxy-group-note-field").classList.toggle("hidden", managed);
  const managedNote = $("#proxy-group-managed-note");
  if (managed) {
    managedNote.textContent = `托管节点：${groupNoteText(g)}（由同步订阅维护）`;
    managedNote.classList.remove("hidden");
  } else {
    managedNote.textContent = "";
    managedNote.classList.add("hidden");
  }
  $("#btn-proxy-group-save").textContent = g ? "保存" : "创建分组";
  $("#proxy-group-mask").classList.remove("hidden");
  $("#proxy-group-name").focus();
}

function closeProxyGroupModal() {
  editingGroupId = null;
  $("#proxy-group-mask").classList.add("hidden");
}

async function saveProxyGroupModal() {
  const name = $("#proxy-group-name").value.trim();
  const url = $("#proxy-group-url").value.trim();
  const note = $("#proxy-group-note").value.trim();
  const enabled = $("#proxy-group-enabled").checked;
  if (!name) return showMsg("请输入分组名称", "err");
  if (editingGroupId === null && !url) return showMsg("请输入代理地址", "err");
  const btn = $("#btn-proxy-group-save");
  btn.disabled = true;
  try {
    if (editingGroupId === null) {
      await api("/api/proxy-groups/create", "POST", { name, proxy_url: url, note, enabled });
      showMsg("分组已创建", "ok");
    } else {
      await api("/api/proxy-groups/update", "POST", { id: editingGroupId, name, proxy_url: url, note, enabled });
      showMsg("分组已更新", "ok");
    }
    closeProxyGroupModal();
    await refreshProxiesPage();
  } catch (e) {
    showMsg((editingGroupId === null ? "创建分组失败: " : "更新分组失败: ") + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

async function deleteProxyGroup(id) {
  const g = PROXY_GROUPS.find((x) => String(x.id) === String(id));
  if (!g) return;
  const ok = await confirmDialog(
    `确认删除分组「${g.name}」？组内 ${g.account_count} 个账号将解绑回全局出口。`,
    { title: "删除分组" },
  );
  if (!ok) return;
  try {
    await api("/api/proxy-groups/delete", "POST", { id: g.id });
    await refreshProxiesPage();
    await loadAccounts();
    renderTable();
    showMsg("分组已删除", "ok");
  } catch (e) {
    showMsg("删除分组失败: " + e.message, "err");
  }
}

// 一键均分：先看后做。打开弹窗时按当前状态渲染参与分组勾选与分配预案（预览接口无副作用），
// 改上限/模式/勾选即时重算；确认后才调用执行接口，执行结果与预案同一算法、同一展示。
const DISTRIBUTE_MODE_HINTS = {
  fill: "只分配未分组账号，已绑定的账号一律不动。算法为最少的组优先，让各组账号数尽量接近。",
  rebalance:
    "所有账号（含已绑定的）按最少的组优先重排：停用、受限或取消勾选的组会被清空，容量不足的账号回到全局代理。",
};

function distributeParams() {
  const max = Number($("#distribute-max").value);
  const mode = document.querySelector('input[name="distribute-mode"]:checked');
  const rebalance = !!mode && mode.value === "rebalance";
  const exclude = [...document.querySelectorAll('#distribute-groups input[type="checkbox"]:not(:checked)')].map((c) =>
    Number(c.dataset.id),
  );
  return { max_per_group: max, rebalance, exclude };
}

function distributeParamsValid(p) {
  return Number.isInteger(p.max_per_group) && p.max_per_group >= 1 && p.max_per_group <= 50;
}

function renderDistributeGroupPick() {
  const usable = PROXY_GROUPS.filter((g) => g.enabled && !g.blocked);
  const box = $("#distribute-groups");
  if (!usable.length) {
    box.innerHTML = `<span class="distribute-count">没有可参与的分组（需要启用且未受限的分组）</span>`;
    return;
  }
  box.innerHTML = usable
    .map(
      (g) => `<label class="distribute-group"><input type="checkbox" data-id="${g.id}" checked />
      <span>${esc(g.name)}</span>${g.region_label ? `<span class="badge">${esc(g.region_label)}</span>` : ""}
      <span class="distribute-count">现有 ${g.account_count ?? 0}</span></label>`,
    )
    .join("");
}

// 渲染预案或执行结果（同一版式）：分组表格 + 将被清空的组 + 回全局代理的账号。
function renderDistributePlan(plan, executed) {
  const groups = plan.groups || [];
  const cleared = plan.cleared || [];
  const leftover = plan.leftover || [];
  const changed = groups.reduce((n, g) => n + Math.abs(g.after - g.existing), 0) + cleared.reduce((n, g) => n + g.existing, 0);

  const title = executed ? "已执行" : "分配预案";
  let html = `<div class="distribute-plan-title">${title}</div>`;
  if (groups.length) {
    html += `<table class="distribute-table"><thead><tr><th>分组</th><th>现有</th><th>之后</th><th>变动</th></tr></thead><tbody>`;
    for (const g of groups) {
      const delta = g.after - g.existing;
      const cls = delta > 0 ? "delta-up" : delta < 0 ? "delta-down" : "";
      const label = g.region_label ? ` <span class="badge">${esc(g.region_label)}</span>` : "";
      html += `<tr><td>${esc(g.name)}${label}</td><td>${g.existing}</td><td>${g.after}</td><td class="mono ${cls}">${delta > 0 ? "+" + delta : delta}</td></tr>`;
      if (g.incoming && g.incoming.length) {
        html += `<tr class="distribute-incoming-row"><td colspan="4">进组：${esc(g.incoming.join("、"))}</td></tr>`;
      }
    }
    html += `</tbody></table>`;
  }
  if (cleared.length) {
    html += `<div class="distribute-cleared">将被清空：${esc(
      cleared.map((g) => `${g.name}（${g.existing} 个）`).join("、"),
    )}</div>`;
  }
  if (leftover.length) {
    html += `<div class="distribute-unassigned"><div class="distribute-unassigned-title">将保持在全局代理（${leftover.length} 个）</div><div class="mono">${esc(leftover.join("、"))}</div></div>`;
  }
  if (!changed && !leftover.length) {
    html += `<div class="distribute-empty">没有需要调整的账号${groups.length ? "（各组都在上限内且已均衡）" : ""}</div>`;
  }
  return html;
}

let distributePreviewTimer = null;

async function refreshDistributePreview() {
  const p = distributeParams();
  const box = $("#distribute-preview");
  if (!distributeParamsValid(p)) {
    box.innerHTML = `<div class="distribute-empty">每组上限需为 1-50 的整数</div>`;
    box.classList.remove("hidden");
    $("#btn-distribute-run").disabled = true;
    return;
  }
  try {
    const plan = await api("/api/proxy-groups/distribute/preview", "POST", p);
    box.innerHTML = renderDistributePlan(plan, false);
    box.classList.remove("hidden");
    $("#btn-distribute-run").disabled = false;
  } catch (e) {
    box.innerHTML = `<div class="distribute-empty">预案计算失败: ${esc(e.message)}</div>`;
    box.classList.remove("hidden");
    $("#btn-distribute-run").disabled = true;
  }
}

function scheduleDistributePreview() {
  clearTimeout(distributePreviewTimer);
  distributePreviewTimer = setTimeout(refreshDistributePreview, 150);
}

async function openDistribute() {
  $("#distribute-form").classList.remove("hidden");
  $("#distribute-result").classList.add("hidden");
  $("#distribute-result").innerHTML = "";
  $("#distribute-max").value = 4;
  document.querySelector('input[name="distribute-mode"][value="fill"]').checked = true;
  $("#distribute-mode-hint").textContent = DISTRIBUTE_MODE_HINTS.fill;
  $("#btn-distribute-run").disabled = false;
  $("#distribute-mask").classList.remove("hidden");
  // 分组勾选来自最新列表（组可能刚被同步/停用）。
  await loadProxyGroups();
  renderDistributeGroupPick();
  refreshDistributePreview();
}

function closeDistribute() {
  $("#distribute-mask").classList.add("hidden");
}

async function runDistribute() {
  const p = distributeParams();
  if (!distributeParamsValid(p)) {
    return showMsg("每组上限必须是 1-50 的整数", "err");
  }
  const btn = $("#btn-distribute-run");
  btn.disabled = true;
  btn.textContent = "执行中…";
  try {
    const plan = await api("/api/proxy-groups/distribute", "POST", p);
    $("#distribute-form").classList.add("hidden");
    const box = $("#distribute-result");
    box.innerHTML = renderDistributePlan(plan, true);
    box.classList.remove("hidden");
    await refreshProxiesPage();
    await loadAccounts();
    const moved = (plan.groups || []).reduce((n, g) => n + (g.incoming || []).length, 0);
    const leftover = (plan.leftover || []).length;
    let msg = `均分完成：调整 ${moved} 个账号`;
    if (leftover) msg += `，${leftover} 个在全局代理`;
    showMsg(msg, "ok");
  } catch (e) {
    showMsg("均分失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
    btn.textContent = "确认执行";
  }
}

// 移除记录：账号审计事件的只读视图（每次移除/过期/失败都留痕，"少了号"可查）。
async function openAccountEvents() {
  $("#account-events-mask").classList.remove("hidden");
  const body = $("#account-events-body");
  body.innerHTML = `<tr><td colspan="5" class="empty">加载中…</td></tr>`;
  try {
    const data = await api("/api/account-events?limit=200");
    const events = data.events || [];
    if (!events.length) {
      body.innerHTML = `<tr><td colspan="5" class="empty">暂无记录</td></tr>`;
      return;
    }
    const label = { removed: "已移除", expired: "已过期", error: "查询失败" };
    const source = { refresh: "刷新", manual: "手动" };
    body.innerHTML = events
      .map(
        (e) => `<tr>
          <td class="mono">${esc(fmtTime(e.created_at))}</td>
          <td class="mono">${esc(e.email)}</td>
          <td><span class="badge ${e.action === "removed" ? "error" : "unknown"}">${esc(label[e.action] || e.action)}</span><span class="distribute-count">（${esc(source[e.source] || e.source || "—")}）</span></td>
          <td>${esc(e.group_name || "—")}</td>
          <td>${esc(e.reason || "—")}</td>
        </tr>`,
      )
      .join("");
  } catch (e) {
    body.innerHTML = `<tr><td colspan="5" class="empty">加载失败: ${esc(e.message)}</td></tr>`;
  }
}

function closeAccountEvents() {
  $("#account-events-mask").classList.add("hidden");
}

// ---- 导入记录 ----
// 每批一块卡片：头行汇总，失败明细常显（email 或 第 N 个 sessionKey + 原因），
// 成功明细折叠（原生 details，零 JS）。记录不含成功条目的 sessionKey；
// 失败条目的 key 按修订设计入库，供「复制失败 sessionKey」导出重试。
let importBatchesCache = [];

async function openImportBatches() {
  $("#import-batches-mask").classList.remove("hidden");
  const body = $("#import-batches-body");
  body.innerHTML = `<div class="empty">加载中…</div>`;
  try {
    const data = await api("/api/import-batches?limit=20");
    importBatchesCache = data.batches || [];
    renderImportBatches(importBatchesCache);
  } catch (e) {
    body.innerHTML = `<div class="empty">加载失败: ${esc(e.message)}</div>`;
  }
}

function renderImportBatches(batches) {
  const body = $("#import-batches-body");
  if (!batches.length) {
    body.innerHTML = `<div class="empty">还没有导入记录</div>`;
    return;
  }
  body.innerHTML = batches
    .map((b) => {
      const failures = b.items.filter((it) => !it.ok);
      const failedKeys = failures.filter((it) => it.session_key);
      const okCount = b.items.length - failures.length;
      const failureRows = failures
        .map(
          (it) => `<div class="import-failure-row">
            <span class="import-failure-who">${esc(it.email || `第 ${Number(it.item_index) + 1} 个 sessionKey`)}</span>
            <span class="batch-group-from">${esc(it.reason || "—")}</span>
          </div>`,
        )
        .join("");
      const okDetails = okCount
        ? `<details class="import-batch-ok"><summary>成功 ${okCount} 个</summary><div class="import-batch-ok-list mono">${b.items
            .filter((it) => it.ok)
            .map((it) => `<div>${esc(it.email)}</div>`)
            .join("")}</div></details>`
        : "";
      const groupLabel = b.proxy_group_id ? groupById(b.proxy_group_id)?.name || `#${b.proxy_group_id}` : "全局（不分组）";
      // 失败 key 已入库的批次才给导出按钮（旧批次/无 key 的批次没有可导内容）。
      const copyBtn = failedKeys.length
        ? `<button class="btn-link" data-copy-failed-keys="${Number(b.id)}">复制失败 sessionKey</button>`
        : "";
      return `<div class="import-batch">
        <div class="import-batch-head">
          <span class="mono">${esc(fmtTime(b.created_at))}</span>
          <span>成功 ${b.imported} / 失败 ${b.failed} / 共 ${b.total}</span>
          <span class="batch-group-from">默认分组：${esc(groupLabel)}</span>
          ${copyBtn}
        </div>
        ${failures.length ? `<div class="import-batch-fails">${failureRows}</div>` : ""}
        ${okDetails}
      </div>`;
    })
    .join("");
}

// copyFailedKeys 把一批的失败 sessionKey 用半角逗号连接写入剪贴板（照"复制模型"先例）。
function copyFailedKeys(batchID) {
  const batch = importBatchesCache.find((b) => Number(b.id) === Number(batchID));
  const keys = (batch?.items || []).filter((it) => !it.ok && it.session_key).map((it) => it.session_key);
  if (!keys.length) return;
  navigator.clipboard?.writeText(keys.join(",")).then(
    () => showMsg(`已复制 ${keys.length} 个失败的 sessionKey（逗号分隔）`, "ok"),
    () => showMsg("复制失败，请手动选择", "err"),
  );
}

function closeImportBatches() {
  $("#import-batches-mask").classList.add("hidden");
}

function openGroupAssign(email) {
  const a = ACCOUNTS.find((x) => x.email === email);
  if (!a) return;
  groupAssignEmail = email;
  $("#group-assign-email").textContent = email;
  fillGroupSelect($("#group-assign-select"), { value: a.proxy_group_id || 0, withDisabledSuffix: true });
  $("#group-assign-mask").classList.remove("hidden");
}

function closeGroupAssign() {
  groupAssignEmail = null;
  $("#group-assign-mask").classList.add("hidden");
}

// ---- 错误账号批量改组 ----
// 列表取自当前筛选出的错误账号（受搜索框影响），默认全选；执行前预览"将把 N 个账号改到 X"。
// 这些账号多数是出口抖动导致的失败，换到可用分组后再刷新一次即可知道是否恢复。

async function openBatchGroup() {
  const rows = filteredAccounts().filter((a) => statusOf(a) === "error");
  if (!rows.length) return showMsg("当前没有错误账号", "ok");
  await loadProxyGroups();
  $("#batch-group-list").innerHTML = rows.map(batchGroupRow).join("");
  fillGroupSelect($("#batch-group-select"), { value: 0, withDisabledSuffix: true });
  $("#batch-group-refresh").checked = true;
  updateBatchGroupState();
  $("#batch-group-mask").classList.remove("hidden");
}

function batchGroupRow(a) {
  const group = accountGroupLabel(a);
  const reason = failureReasonOf(a) || "—";
  const known = reason !== "—";
  return `<label class="batch-group-row">
    <input type="checkbox" value="${esc(a.email)}" checked />
    <span class="mono batch-group-email" title="${esc(a.email)}">${esc(a.email)}</span>
    <span class="batch-group-from" title="${esc(group)}">${esc(group)}</span>
    <span class="batch-group-reason${known ? " status-reason" : " region-empty"}" title="${esc(reason)}">${esc(reason)}</span>
  </label>`;
}

function batchGroupSelection() {
  return [...document.querySelectorAll("#batch-group-list input:checked")].map((input) => input.value);
}

function groupTargetLabel(groupID) {
  if (!groupID) return "全局（不分组）";
  return (groupById(groupID) || {}).name || `#${groupID}`;
}

// 同步勾选框与预览：已选数量、全选框的三态、"将把 N 个账号改到「X」"。
function updateBatchGroupState() {
  const inputs = [...document.querySelectorAll("#batch-group-list input")];
  const chosen = inputs.filter((input) => input.checked).length;
  const all = $("#batch-group-all");
  all.checked = inputs.length > 0 && chosen === inputs.length;
  all.indeterminate = chosen > 0 && chosen < inputs.length;
  $("#batch-group-count").textContent = `已选 ${chosen}/${inputs.length}`;
  const target = groupTargetLabel(Number($("#batch-group-select").value) || 0);
  $("#batch-group-preview").textContent = chosen ? `将把 ${chosen} 个账号改到「${target}」` : "请先勾选要改组的账号";
  $("#btn-batch-group-run").disabled = !chosen;
}

function closeBatchGroup() {
  $("#batch-group-mask").classList.add("hidden");
}

async function runBatchGroup() {
  const emails = batchGroupSelection();
  const groupID = Number($("#batch-group-select").value) || 0;
  const shouldRefresh = $("#batch-group-refresh").checked;
  const btn = $("#btn-batch-group-run");
  btn.disabled = true;
  btn.textContent = "改组中…";
  try {
    const res = await api("/api/accounts/batch-group", "POST", { emails, proxy_group_id: groupID });
    const moved = res.emails || [];
    closeBatchGroup();
    await Promise.all([loadAccounts(), loadProxyGroups()]);
    // 分组表的账号数变了，同步刷新。
    renderProxyGroups();
    let msg = `已将 ${moved.length} 个账号改到「${groupTargetLabel(groupID)}」`;
    let tally = null;
    if (shouldRefresh && moved.length) {
      setProgress("#refresh-all-progress", 0, moved.length);
      tally = await refreshAccounts(moved, (done, total) => setProgress("#refresh-all-progress", done, total));
      setProgress("#refresh-all-progress", moved.length, moved.length, "刷新完成");
      await loadAccounts();
      msg += `；刷新：${refreshSummary(tally)}`;
    }
    showMsg(msg, tally && failedCount(tally) ? "err" : "ok");
  } catch (e) {
    showMsg("批量改组失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
    btn.textContent = "执行改组";
  }
}

async function saveGroupAssign() {
  if (!groupAssignEmail) return;
  const email = groupAssignEmail;
  const gid = Number($("#group-assign-select").value) || 0;
  const btn = $("#btn-group-assign-save");
  btn.disabled = true;
  try {
    await api("/api/accounts/update", "POST", { email, proxy_group_id: gid });
    closeGroupAssign();
    await loadProxyGroups();
    await loadAccounts();
    showMsg("分组已更新", "ok");
  } catch (e) {
    showMsg("更新分组失败: " + e.message, "err");
  } finally {
    btn.disabled = false;
  }
}

let logsPage = 1;
let logsPageSize = 10;
let logsTotal = 0;
let logsAccount = "";
const fmtSeconds = (ms) => ms ? `${(ms / 1000).toFixed(2)} s` : "—";
const logNumbers = new Intl.NumberFormat("zh-CN");

async function loadLogs() {
  const body = $("#logs-body");
  const offset = (logsPage - 1) * logsPageSize;
  try {
    const accountParam = logsAccount ? `&account=${encodeURIComponent(logsAccount)}` : "";
    const data = await api(`/api/logs?limit=${logsPageSize}&offset=${offset}${accountParam}`);
    const logs = data.logs || [];
    logsTotal = data.total || 0;
    $("#logs-stats").textContent = `共 ${logNumbers.format(logsTotal)} 次调用`;
    if (!logs.length) {
      body.innerHTML = `<tr><td colspan="11" class="empty">暂无调用日志</td></tr>`;
      updateLogSelection();
      renderLogsPager();
      return;
    }
    body.innerHTML = logs
      .map((l) => {
        const output = l.output_tokens + (l.thinking_tokens ?? 0);
        const hasUsage = l.success || l.input_tokens > 0 || output > 0;
        const firstTone = l.first_token_ms === 0 ? "muted" : l.first_token_ms <= 3000 ? "ok" : l.first_token_ms <= 10000 ? "warn" : "err";
        const durationTone = l.duration_ms === 0 ? "muted" : l.duration_ms <= 30000 ? "ok" : l.duration_ms <= 60000 ? "warn" : "err";
        return `<tr data-log-id="${l.id}" class="${l.success ? "" : "log-failed"}">
        <td><input class="log-check" type="checkbox" value="${l.id}" aria-label="选择日志 ${l.id}"></td>
        <td class="log-time"><time datetime="${esc(l.created_at)}">${esc(fmtTime(l.created_at))}</time></td>
        <td>${l.account ? `<button class="log-copy log-account" data-copy="${esc(l.account)}" title="${esc(l.account)} · 点击复制">${esc(l.account)}</button>` : '<span class="log-secondary">未分配</span>'}</td>
        <td><button class="log-copy log-model" data-copy="${esc(l.model)}" title="${esc(l.model)} · 点击复制"><img src="/static/claude.svg" alt="" width="15" height="15"><span>${esc(l.model)}</span></button></td>
        <td class="log-effort">${l.effort ? `<span class="log-effort-value" title="思考力度">${esc(l.effort)}</span>` : '<span class="log-secondary">—</span>'}</td>
        <td class="log-mode"><span class="${l.stream ? "is-stream" : ""}">${l.stream ? "流式" : "非流式"}</span></td>
        <td class="log-tps">${l.tps > 0 ? l.tps.toFixed(1) : "—"}</td>
        <td class="log-status-col"><span class="log-status ${l.success ? "ok" : "err"}">${l.success ? "成功" : "失败"}${l.status_code ? ` · ${l.status_code}` : ""}</span></td>
        <td class="log-token">${hasUsage ? `<b>${logNumbers.format(l.input_tokens)}</b><i>/</i><b>${logNumbers.format(output)}</b>` : '<span class="log-secondary">—</span>'}</td>
        <td class="log-performance"><span class="log-latency ${firstTone}"><small>首字</small><b>${fmtSeconds(l.first_token_ms)}</b></span><span class="log-latency ${durationTone}"><small>总计</small><b>${fmtSeconds(l.duration_ms)}</b></span></td>
        <td class="log-details"><button class="log-open act-log-detail" data-id="${l.id}" aria-label="查看调用 ${l.id} 详情" title="${esc(l.error)}">${l.error ? `<span class="log-error-preview">${esc(l.error)}</span>` : "查看详情"}</button></td>
      </tr>`;
      })
      .join("");
    updateLogSelection();
    renderLogsPager();
  } catch (e) {
    $("#logs-stats").textContent = "";
    body.innerHTML = `<tr><td colspan="10" class="empty">加载失败：${esc(e.message)}</td></tr>`;
    updateLogSelection();
  }
}

function updateLogSelection() {
  const checks = [...document.querySelectorAll(".log-check")];
  const selected = checks.filter((el) => el.checked);
  $("#logs-check-all").checked = checks.length > 0 && selected.length === checks.length;
  $("#logs-check-all").indeterminate = selected.length > 0 && selected.length < checks.length;
  $("#btn-logs-delete").disabled = selected.length === 0;
  $("#btn-logs-delete").textContent = selected.length ? `删除选中（${selected.length}）` : "删除选中";
}

async function deleteSelectedLogs() {
  const ids = [...document.querySelectorAll(".log-check:checked")].map((el) => Number(el.value));
  if (!ids.length || !(await confirmDialog(`确认删除选中的 ${ids.length} 条日志？`, { title: "删除日志" }))) return;
  try {
    const data = await api("/api/logs/delete", "POST", { ids });
    logsPage = 1;
    await loadLogs();
    showMsg(`已删除 ${data.removed} 条日志`, "ok");
  } catch (e) {
    showMsg("删除日志失败：" + e.message, "err");
  }
}

async function trimLogs() {
  const keep = Number($("#logs-keep").value);
  if (!Number.isInteger(keep) || keep < 0) return showMsg("保留条数必须是非负整数", "err");
  if (!(await confirmDialog(`确认仅保留最近 ${keep} 条日志？`, { title: "清理日志" }))) return;
  try {
    const data = await api("/api/logs/delete", "POST", { keep });
    logsPage = 1;
    await loadLogs();
    showMsg(`已清理 ${data.removed} 条日志`, "ok");
  } catch (e) {
    showMsg("清理日志失败：" + e.message, "err");
  }
}

async function showLogDetail(id) {
  try {
    const data = await api(`/api/logs/${id}`);
    const l = data.log;
    $("#log-detail-title").innerHTML = `调用详情 <span>#${l.id}</span>`;
    $("#log-detail-body").innerHTML = `
      <div class="log-detail-meta">
        <div class="log-meta-item"><small>请求</small><b>${esc(l.endpoint)}</b><span class="model-icon-label">${esc(l.model || "—")}</span></div>
        ${logMeta("账号", l.account || "—")}
        ${logMeta("结果", `${l.success ? "成功" : "失败"} · HTTP ${l.status_code || "—"}`, fmtTime(l.created_at))}
        ${logMeta("性能", `${fmtSeconds(l.first_token_ms)} 首字`, `${Number(l.tps || 0).toFixed(1)} TPS · ${fmtSeconds(l.duration_ms)} 总耗时`)}
        ${logMeta("可见思考", l.thinking_tokens == null ? "未记录" : `${l.thinking_tokens} 估算 Token`)}
        ${logMeta("思考力度", l.effort || "默认（未指定）")}
        ${logMeta("用量来源", "可见文本估算", "缓存用量未提供")}
      </div>
      ${l.error ? `<div class="log-error-box"><b>请求错误</b><span>${esc(l.error)}</span></div>` : ""}
      <section class="log-detail-section"><div class="log-section-head"><div><small>REQUEST</small><h3>请求消息</h3></div><span>${l.input_tokens || 0} 估算 Token</span></div>${renderLogRequest(l.request)}</section>
      <section class="log-detail-section"><div class="log-section-head"><div><small>RESPONSE</small><h3>模型输出</h3></div><span>${l.output_tokens || 0} 估算 Token</span></div>${l.response ? `<div class="log-response">${renderMarkdown(l.response)}</div>` : detailDisabled()}</section>`;
    switchPage("log-detail");
    window.scrollTo(0, 0);
  } catch (e) {
    showMsg("加载日志详情失败: " + e.message, "err");
  }
}

function logMeta(label, value, sub = "") {
  return `<div class="log-meta-item"><small>${esc(label)}</small><b>${esc(value)}</b>${sub ? `<span>${esc(sub)}</span>` : ""}</div>`;
}

function detailDisabled() {
  return `<div class="log-detail-off"><b>未记录详细内容</b><span>可在系统管理中开启“记录详细请求日志”。</span></div>`;
}

function renderLogRequest(value) {
  if (!value) return detailDisabled();
  if (typeof value === "string") {
    try { value = JSON.parse(value); } catch { return `<pre class="log-detail-text">${esc(value)}</pre>`; }
  }
  const rows = [];
  if (value.system) rows.push({ role: "system", content: value.system });
  if (value.instructions) rows.push({ role: "system", content: value.instructions });
  const input = value.messages ?? value.input;
  if (Array.isArray(input)) rows.push(...input);
  else if (input != null) rows.push({ role: "user", content: input });
  const messages = rows.map(renderLogMessage).join("");
  const nav = rows.length > 1 ? `<nav class="log-message-nav"><small>消息目录 · ${rows.length}</small>${rows.map((row, i) => `<button class="log-nav-item${i ? "" : " active"}" data-target="log-message-${i}"><b>${String(i + 1).padStart(2, "0")}</b><span>${esc(logRole(row))}</span><em>${esc(logPreview(row))}</em></button>`).join("")}</nav>` : "";
  const tools = Array.isArray(value.tools) && value.tools.length
    ? `<details class="log-tools"><summary>${value.tools.length} 个工具定义</summary><pre>${esc(JSON.stringify(value.tools, null, 2))}</pre></details>` : "";
  return messages || tools ? `<div class="${nav ? "log-request-layout" : ""}">${nav}<div class="log-messages">${messages}</div></div>${tools}` : `<pre class="log-detail-text">${esc(JSON.stringify(value, null, 2))}</pre>`;
}

function logRole(message) {
  const role = message.role || message.type || "input";
  return { system: "SYSTEM", user: "USER", assistant: "ASSISTANT", tool: "TOOL", function_call: "FUNCTION", function_call_output: "RESULT" }[role] || role.toUpperCase();
}

function logPreview(message) {
  const content = message.content ?? message.output ?? message.arguments ?? message.name ?? "";
  const text = typeof content === "string" ? content : Array.isArray(content) ? content.map((part) => part.text || part.content || part.name || part.type || "").join(" ") : JSON.stringify(content);
  return text.replace(/\s+/g, " ").trim().slice(0, 28) || "—";
}

function renderLogMessage(message, index) {
  const role = message.role || message.type || "input";
  const content = message.content ?? message.output ?? message.arguments ?? message;
  return `<article id="log-message-${index}" class="log-message role-${esc(role)}"><header><span>${esc(logRole(message))}</span>${message.name ? `<b>${esc(message.name)}</b>` : ""}${message.call_id || message.tool_call_id ? `<code>${esc(message.call_id || message.tool_call_id)}</code>` : ""}</header><div>${renderLogContent(content)}</div></article>`;
}

function renderLogContent(content) {
  if (typeof content === "string") return `<div class="log-message-text">${renderMarkdown(content)}</div>`;
  if (!Array.isArray(content)) return `<pre>${esc(JSON.stringify(content, null, 2))}</pre>`;
  return content.map((part) => {
    if (part.type === "text" || part.type === "input_text" || part.type === "output_text") return `<div class="log-message-text">${renderMarkdown(part.text || "")}</div>`;
    const url = part.image_url?.url || part.image_url || (part.type === "image" && part.source?.data ? `data:${part.source.media_type};base64,${part.source.data}` : "");
    if (url && /^data:image\//.test(url) && !url.includes("[媒体内容未保存")) return `<figure class="log-image"><img src="${esc(url)}" alt="请求图片"><figcaption>${esc(part.type)}</figcaption></figure>`;
    return `<div class="log-block"><span>${esc(part.type || "block")}</span><pre>${esc(JSON.stringify(part, null, 2))}</pre></div>`;
  }).join("");
}

function renderLogsPager() {
  const pager = $("#logs-pager");
  const totalPages = Math.max(1, Math.ceil(logsTotal / logsPageSize));
  if (totalPages <= 1) {
    pager.innerHTML = `<span class="pager-info">共 ${logsTotal} 条</span>`;
    return;
  }
  const btn = (label, page, disabled, active) =>
    `<button class="page-btn${active ? " active" : ""}" data-lpage="${page}"${disabled ? " disabled" : ""}>${label}</button>`;
  const pages = [];
  const add = (p) => {
    if (!pages.includes(p) && p >= 1 && p <= totalPages) pages.push(p);
  };
  add(1);
  add(2);
  for (let p = logsPage - 1; p <= logsPage + 1; p++) add(p);
  add(totalPages - 1);
  add(totalPages);
  pages.sort((a, b) => a - b);

  let html = btn("上一页", logsPage - 1, logsPage === 1, false);
  let prev = 0;
  for (const p of pages) {
    if (prev && p - prev > 1) html += `<span class="page-gap">…</span>`;
    html += btn(p, p, false, p === logsPage);
    prev = p;
  }
  html += btn("下一页", logsPage + 1, logsPage === totalPages, false);
  html += `<span class="pager-info">共 ${logsTotal} 条 · ${logsPage}/${totalPages} 页</span>`;
  pager.innerHTML = html;
}

async function logout() {
  await fetch("/api/logout", { method: "POST" });
  clearAuth();
  window.location.href = "/";
}

$("#nav").addEventListener("click", (e) => {
  const item = e.target.closest(".nav-item");
  if (item) switchPage(item.dataset.page);
});

$("#account-models").addEventListener("click", (e) => {
  const btn = e.target.closest(".model-pill");
  if (!btn) return;
  const model = btn.dataset.model;
  navigator.clipboard?.writeText(model).then(
    () => showMsg(`已复制模型：${model}`, "ok"),
    () => showMsg("复制失败，请手动选择", "err"),
  );
});

$("#btn-refresh").addEventListener("click", refreshAccountsPage);
$("#btn-refresh-all").addEventListener("click", refreshAllAccounts);
$("#btn-import").addEventListener("click", () => {
  $("#import-progress").classList.add("hidden");
  resetImportFailures();
  fillGroupSelect($("#import-proxy-group"), { value: 0, globalLabel: "不绑定" });
  $("#import-mask").classList.remove("hidden");
  $("#import-keys").focus();
});
$("#btn-import-submit").addEventListener("click", importAccounts);
$("#btn-import-refill").addEventListener("click", runImportRefill);
for (const id of ["#btn-import-cancel", "#import-close"]) {
  $(id).addEventListener("click", () =>
    $("#import-mask").classList.add("hidden"),
  );
}
$("#import-mask").addEventListener("click", (e) => {
  if (e.target === $("#import-mask")) $("#import-mask").classList.add("hidden");
});
$("#btn-del-expired").addEventListener("click", deleteExpired);
$("#btn-cfg-save").addEventListener("click", saveConfig);
$("#btn-logout").addEventListener("click", logout);
$("#btn-key-create").addEventListener("click", openCreateKey);
$("#btn-test-send").addEventListener("click", sendTestChat);
$("#btn-chat-clear").addEventListener("click", () => {
  chatHistory = [];
  chatImages = [];
  $("#chat-attachments").innerHTML = "";
  renderChat();
});
$("#chat-image").addEventListener("change", (e) => {
  readChatImages(e.target.files);
  e.target.value = "";
});
$("#chat-attachments").addEventListener("click", (e) => {
  const btn = e.target.closest("button[data-index]");
  if (!btn) return;
  chatImages.splice(Number(btn.dataset.index), 1);
  readChatImages([]);
});
$("#test-message").addEventListener("keydown", (e) => {
  if (e.key === "Enter" && !e.shiftKey) {
    e.preventDefault();
    sendTestChat();
  }
});
$("#test-message").addEventListener("paste", (e) => {
  const files = Array.from(e.clipboardData?.items || [])
    .filter((item) => item.kind === "file" && item.type.startsWith("image/"))
    .map((item) => item.getAsFile())
    .filter(Boolean);
  if (!files.length) return;
  e.preventDefault();
  readChatImages(files);
});
$("#btn-logs-refresh").addEventListener("click", () => {
  logsPage = 1;
  loadLogs();
});
$("#btn-logs-delete").addEventListener("click", deleteSelectedLogs);
$("#btn-logs-trim").addEventListener("click", trimLogs);
$("#logs-check-all").addEventListener("change", (e) => {
  document.querySelectorAll(".log-check").forEach((el) => (el.checked = e.target.checked));
  updateLogSelection();
});
$("#logs-page-size").addEventListener("change", (e) => {
  logsPageSize = Number(e.target.value) || 10;
  logsPage = 1;
  loadLogs();
});
$("#logs-account-filter").addEventListener("change", (e) => {
  logsAccount = e.target.value;
  logsPage = 1;
  loadLogs();
});
$("#logs-pager").addEventListener("click", (e) => {
  const btn = e.target.closest(".page-btn");
  if (!btn || btn.disabled) return;
  const p = Number(btn.dataset.lpage);
  if (p && p !== logsPage) {
    logsPage = p;
    loadLogs();
  }
});
$("#logs-body").addEventListener("click", async (e) => {
  const copy = e.target.closest("[data-copy]");
  if (copy) {
    try {
      await navigator.clipboard.writeText(copy.dataset.copy);
      showMsg("已复制", "ok");
    } catch {
      showMsg("复制失败，请手动选择", "err");
    }
    return;
  }
  if (e.target.classList.contains("log-check")) updateLogSelection();
  const btn = e.target.closest(".act-log-detail");
  const row = e.target.closest("tr[data-log-id]");
  if (btn || (row && !e.target.closest("input"))) showLogDetail(btn?.dataset.id || row.dataset.logId);
});
$("#log-detail-back").addEventListener("click", () => switchPage("logs"));
$("#log-detail-body").addEventListener("click", (e) => {
  const item = e.target.closest(".log-nav-item");
  if (!item) return;
  item.parentElement.querySelector(".active")?.classList.remove("active");
  item.classList.add("active");
  document.getElementById(item.dataset.target).scrollIntoView({ behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth", block: "start" });
});

$("#keys-body").addEventListener("click", (e) => {
  const tr = e.target.closest("tr[data-id]");
  if (!tr) return;
  if (e.target.classList.contains("act-key-del")) deleteKey(tr.dataset.id);
  else if (e.target.classList.contains("act-key-edit")) openEditKey(tr.dataset.id);
  else if (e.target.classList.contains("act-copy")) {
    const key = tr.querySelector(".k")?.textContent || "";
    navigator.clipboard?.writeText(key).then(
      () => showMsg("已复制密钥", "ok"),
      () => showMsg("复制失败，请手动选择", "err"),
    );
  }
});
$("#btn-key-edit-save").addEventListener("click", saveKeyModal);
for (const id of ["#btn-key-edit-cancel", "#key-edit-close"]) {
  $(id).addEventListener("click", closeEditKey);
}
$("#key-edit-mask").addEventListener("click", (e) => {
  if (e.target === $("#key-edit-mask")) closeEditKey();
});

$("#btn-group-create").addEventListener("click", () => openProxyGroupModal(null));
$("#btn-group-distribute").addEventListener("click", openDistribute);
$("#btn-subscription-save").addEventListener("click", saveSubscription);
$("#btn-subscription-cancel").addEventListener("click", cancelSubscriptionEdit);
for (const id of ["#sub-name", "#sub-url"]) {
  $(id).addEventListener("keydown", (e) => {
    if (e.key === "Enter") saveSubscription();
  });
}
// 订阅列表里的"编辑 / 删除"是动态生成的按钮，用事件委托。
$("#subscription-body").addEventListener("click", (e) => {
  const edit = e.target.closest("[data-sub-edit]");
  if (edit) {
    editingSubId = Number(edit.dataset.subEdit);
    renderSubscriptionForm();
    $("#sub-name").focus();
    return;
  }
  const del = e.target.closest("[data-sub-delete]");
  if (del) deleteSubscription(Number(del.dataset.subDelete));
});
$("#btn-mihomo-sync").addEventListener("click", syncMihomo);
$("#btn-mihomo-stop").addEventListener("click", stopMihomo);
$("#btn-blocked-regions-save").addEventListener("click", saveBlockedRegions);
$("#btn-region-check").addEventListener("click", checkRegion);
// toggle 的开合委托仍在各表容器；菜单项点击统一走下面的 document 级分发——
// portal 后菜单在 body 里，表格容器收不到它的点击。
$("#proxy-groups-body").addEventListener("click", (e) => {
  const toggle = e.target.closest(".actions-toggle");
  if (toggle) toggleActionsMenu(toggle);
});
// 勾选列：单行勾选同步集合，全选框三态联动，批量删除按钮随选中数显隐。
$("#proxy-groups-body").addEventListener("change", (e) => {
  const check = e.target.closest(".group-check");
  if (!check) return;
  const id = Number(check.dataset.id);
  if (check.checked) groupSel.add(id);
  else groupSel.delete(id);
  updateGroupBatchState();
});
$("#proxy-groups-check-all").addEventListener("change", (e) => {
  for (const input of document.querySelectorAll("#proxy-groups-body .group-check")) {
    input.checked = e.target.checked;
    const id = Number(input.dataset.id);
    if (e.target.checked) groupSel.add(id);
    else groupSel.delete(id);
  }
  updateGroupBatchState();
});
$("#btn-group-batch-delete").addEventListener("click", runGroupBatchDelete);
$("#btn-proxy-group-save").addEventListener("click", saveProxyGroupModal);
for (const id of ["#btn-proxy-group-cancel", "#proxy-group-edit-close"]) {
  $(id).addEventListener("click", closeProxyGroupModal);
}
$("#proxy-group-mask").addEventListener("click", (e) => {
  if (e.target === $("#proxy-group-mask")) closeProxyGroupModal();
});
$("#btn-distribute-run").addEventListener("click", runDistribute);
for (const id of ["#btn-distribute-cancel", "#distribute-close"]) {
  $(id).addEventListener("click", closeDistribute);
}
// 模式切换更新提示语，上限/模式/参与勾选的任何变化都重算预案。
for (const radio of document.querySelectorAll('input[name="distribute-mode"]')) {
  radio.addEventListener("change", () => {
    const mode = document.querySelector('input[name="distribute-mode"]:checked').value;
    $("#distribute-mode-hint").textContent = DISTRIBUTE_MODE_HINTS[mode];
    scheduleDistributePreview();
  });
}
$("#distribute-max").addEventListener("input", scheduleDistributePreview);
$("#distribute-groups").addEventListener("change", scheduleDistributePreview);
$("#distribute-mask").addEventListener("click", (e) => {
  if (e.target === $("#distribute-mask")) closeDistribute();
});
$("#btn-group-assign-save").addEventListener("click", saveGroupAssign);
$("#btn-account-events").addEventListener("click", openAccountEvents);
for (const id of ["#btn-account-events-close", "#account-events-close"]) {
  $(id).addEventListener("click", closeAccountEvents);
}
$("#account-events-mask").addEventListener("click", (e) => {
  if (e.target === $("#account-events-mask")) closeAccountEvents();
});
$("#btn-import-batches").addEventListener("click", openImportBatches);
$("#import-batches-body").addEventListener("click", (e) => {
  const btn = e.target.closest("[data-copy-failed-keys]");
  if (btn) copyFailedKeys(btn.dataset.copyFailedKeys);
});
for (const id of ["#btn-import-batches-close", "#import-batches-close"]) {
  $(id).addEventListener("click", closeImportBatches);
}
$("#import-batches-mask").addEventListener("click", (e) => {
  if (e.target === $("#import-batches-mask")) closeImportBatches();
});
for (const id of ["#btn-group-assign-cancel", "#group-assign-close"]) {
  $(id).addEventListener("click", closeGroupAssign);
}
$("#group-assign-mask").addEventListener("click", (e) => {
  if (e.target === $("#group-assign-mask")) closeGroupAssign();
});
$("#btn-batch-group").addEventListener("click", openBatchGroup);
for (const id of ["#btn-batch-group-cancel", "#batch-group-close"]) {
  $(id).addEventListener("click", closeBatchGroup);
}
$("#batch-group-mask").addEventListener("click", (e) => {
  if (e.target === $("#batch-group-mask")) closeBatchGroup();
});
$("#batch-group-all").addEventListener("change", (e) => {
  document.querySelectorAll("#batch-group-list input").forEach((input) => (input.checked = e.target.checked));
  updateBatchGroupState();
});
$("#batch-group-list").addEventListener("change", updateBatchGroupState);
$("#batch-group-select").addEventListener("change", updateBatchGroupState);
$("#btn-batch-group-run").addEventListener("click", runBatchGroup);

for (const id of ["#btn-sub-delete-cancel", "#sub-delete-close"]) {
  $(id).addEventListener("click", closeSubDeleteModal);
}
$("#sub-delete-mask").addEventListener("click", (e) => {
  if (e.target === $("#sub-delete-mask")) closeSubDeleteModal();
});
$("#sub-delete-cascade").addEventListener("change", updateSubDeleteWarn);
$("#btn-sub-delete-run").addEventListener("click", runSubDelete);

$("#detail-close").addEventListener("click", closeDetail);
$("#detail-mask").addEventListener("click", (e) => {
  if (e.target === $("#detail-mask")) closeDetail();
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && !$("#detail-mask").classList.contains("hidden"))
    closeDetail();
  if (e.key === "Escape" && !$("#key-edit-mask").classList.contains("hidden"))
    closeEditKey();
  if (e.key === "Escape") {
    // 操作菜单的 Esc 关闭在下方带焦点归还的处理器里（这里再关会抢在它前面）。
    $("#import-mask").classList.add("hidden");
    $("#distribute-mask").classList.add("hidden");
    if (!$("#proxy-group-mask").classList.contains("hidden"))
      closeProxyGroupModal();
    if (!$("#group-assign-mask").classList.contains("hidden"))
      closeGroupAssign();
    $("#batch-group-mask").classList.add("hidden");
    if (!$("#sub-delete-mask").classList.contains("hidden"))
      closeSubDeleteModal();
    if (!$("#import-batches-mask").classList.contains("hidden"))
      closeImportBatches();
  }
});

// 点击的统一处理：portal 菜单里的菜单项按 owner toggle 找回所属行分发（分组/账号各自
// 的动作与原来完全一致）；其余任何点击（表格空白处、页面其他区域）都收起菜单。
// 点击 toggle 与菜单本体不在这里收起——toggle 的开合由表格委托处理。
document.addEventListener("click", (e) => {
  const inActions = e.target.closest(".actions-menu") || e.target.closest(".actions-list");
  if (!inActions) {
    closeAllActionsMenus();
    return;
  }
  const item = e.target.closest(".actions-item");
  if (!item) return;
  const list = item.closest(".actions-list");
  const toggle = list && ownerToggleOf(list);
  if (!toggle) return;
  closeAllActionsMenus();
  if (toggle.closest("#proxy-groups-body")) {
    const tr = toggle.closest("tr[data-id]");
    if (!tr) return;
    if (item.dataset.action === "edit") {
      const g = PROXY_GROUPS.find((x) => String(x.id) === String(tr.dataset.id));
      if (g) openProxyGroupModal(g);
    } else if (item.dataset.action === "check") checkGroupRegion(tr.dataset.id);
    else if (item.dataset.action === "del") deleteProxyGroup(tr.dataset.id);
  } else if (toggle.closest("#acc-body")) {
    const tr = toggle.closest("tr[data-email]");
    if (!tr) return;
    const email = tr.dataset.email;
    // 菜单项节点已随菜单移除，加载态传 toggle（留在行内，刷新期间可见）。
    if (item.dataset.action === "refresh") refreshAccount(email, toggle);
    else if (item.dataset.action === "detail") openDetail(email);
    else if (item.dataset.action === "group-assign") openGroupAssign(email);
    else if (item.dataset.action === "del") deleteOne(email);
  }
});

// portal 菜单的归属与联动：菜单项通过 data-owner 找回来源 toggle，再取其所在行走
// 各自的分发（见上方 document 级 click 处理）；滚动/resize 会移动锚点，直接关闭比
// 跟随重定位更稳。
function ownerToggleOf(list) {
  const id = list.dataset.owner;
  return id ? document.querySelector(`.actions-toggle[data-owner-id="${CSS.escape(id)}"]`) : null;
}

let actionsMenuOwnerSeq = 0;

window.addEventListener("scroll", closeAllActionsMenus, true);
window.addEventListener("resize", closeAllActionsMenus);

// Escape 关闭 portal 菜单并把焦点还给 toggle（与其他弹层的 Esc 处理并列）。
document.addEventListener("keydown", (e) => {
  if (e.key !== "Escape") return;
  const open = document.querySelector(".actions-list[data-owner]");
  if (!open) return;
  const toggle = ownerToggleOf(open);
  closeAllActionsMenus();
  if (toggle) toggle.focus();
});

$("#status-tabs").addEventListener("click", (e) => {
  const tab = e.target.closest(".tab");
  if (!tab) return;
  filterStatus = tab.dataset.status;
  curPage = 1;
  $("#status-tabs")
    .querySelectorAll(".tab")
    .forEach((t) => t.classList.remove("active"));
  tab.classList.add("active");
  renderTable();
});

function updateSortIndicators() {
  $("#acc-head")
    .querySelectorAll("th.sortable")
    .forEach((th) => {
      const active = th.dataset.sortKey === sortKey;
      th.setAttribute(
        "aria-sort",
        active ? (sortDir === "asc" ? "ascending" : "descending") : "none",
      );
      th.classList.toggle("sort-asc", active && sortDir === "asc");
      th.classList.toggle("sort-desc", active && sortDir === "desc");
    });
}

// 用量列表头三态切换：降序（用量最高在前）→ 升序 → 恢复默认导入顺序。
$("#acc-head").addEventListener("click", (e) => {
  const btn = e.target.closest(".th-sort");
  if (!btn) return;
  const key = btn.closest("th").dataset.sortKey;
  if (sortKey !== key) {
    sortKey = key;
    sortDir = "desc";
  } else if (sortDir === "desc") {
    sortDir = "asc";
  } else {
    sortKey = "";
    sortDir = "desc";
  }
  curPage = 1;
  updateSortIndicators();
  renderTable();
});
updateSortIndicators();

let searchTimer = null;
$("#search").addEventListener("input", (e) => {
  searchKw = e.target.value;
  curPage = 1;
  clearTimeout(searchTimer);
  searchTimer = setTimeout(renderTable, 150);
});

$("#page-size").addEventListener("change", (e) => {
  pageSize = parseInt(e.target.value, 10) || 20;
  curPage = 1;
  renderTable();
});

$("#pager").addEventListener("click", (e) => {
  const btn = e.target.closest(".page-btn");
  if (!btn || btn.disabled) return;
  const p = parseInt(btn.dataset.page, 10);
  if (p >= 1) {
    curPage = p;
    renderTable();
  }
});

$("#acc-body").addEventListener("click", (e) => {
  const toggle = e.target.closest(".actions-toggle");
  if (toggle) toggleActionsMenu(toggle);
});

const overview = initOverview($("#page-overview"), api, showMsg);
const pool = initPool($("#page-pool"));
if (currentRole !== "admin") {
  adminRoot
    .querySelectorAll('.nav-item:not([data-page="pool"])')
    .forEach((el) => el.classList.add("hidden"));
}
switchPage(initialPage);
}

function initLogin() {
  const loginRoot = document.querySelector(".view-login");
  const form = loginRoot.querySelector("#form");
  const errEl = loginRoot.querySelector("#err");
  const btn = loginRoot.querySelector("#btn");
  const credentialEl = loginRoot.querySelector("#credential");

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    errEl.textContent = "";
    btn.disabled = true;
    try {
      const res = await fetch("/api/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          credential: credentialEl.value,
        }),
      });
      if (res.ok) {
        const { role } = await res.json();
        saveAuth(credentialEl.value, role);
        boot();
        return;
      }
      const data = await res.json().catch(() => ({}));
      errEl.textContent = data.error || "登录失败";
    } catch (e) {
      errEl.textContent = "网络错误：" + e.message;
    } finally {
      btn.disabled = false;
    }
  });
}

function initPool(poolRoot) {
  const $pool = (sel) => poolRoot.querySelector(sel);
  const listEl = $pool("#pool-list");
  const countEl = $pool("#pool-count");
  const pagerEl = $pool("#pool-pager");

  let accounts = [];
  let current = "";
  let curPage = 1;
  const pageSize = 24;

  const statusLabel = {
    active: "正常",
    expired: "已失效",
    error: "错误",
    unknown: "未查询",
  };
  const iconArrow =
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M5 12h14M13 6l6 6-6 6"/></svg>';

  function render() {
    if (!accounts.length) {
      countEl.textContent = "";
      listEl.innerHTML = `<div class="empty">号池暂无可用账号</div>`;
      pagerEl.innerHTML = "";
      return;
    }
    countEl.textContent = `（共 ${accounts.length} 个）`;

    const totalPages = Math.max(1, Math.ceil(accounts.length / pageSize));
    if (curPage > totalPages) curPage = totalPages;
    const start = (curPage - 1) * pageSize;
    const pageRows = accounts.slice(start, start + pageSize);

    listEl.innerHTML = pageRows
      .map((a, i) => {
        const st = a.status || "unknown";
        const isCur = a.email === current;
        const no = start + i + 1;
        return `<div class="pool-card${isCur ? " current" : ""}" data-email="${esc(a.email)}">
          <div class="pool-card-head">
            <span class="card-logo"><img src="/static/claude.svg" alt="Claude"></span>
            <div class="acc-no">账号 #${no}${isCur ? ` <span class="curtag">当前</span>` : ""}</div>
            <div class="card-state">
              <span class="st ${esc(st)}"><span class="dot"></span>${esc(statusLabel[st] || st)}</span>
            </div>
          </div>
          <div class="pool-card-body">
            <div class="meta">
              <span class="pool-email">${esc(a.email)}</span>
            </div>
            <div class="pool-usage">
              <div><span class="pool-usage-label">5 小时用量</span>${renderAccountUsage(a, "5h")}</div>
              <div><span class="pool-usage-label">7 天用量</span>${renderAccountUsage(a, "7d")}</div>
            </div>
            ${a.usage_updated_at ? `<div class="meta">记录于 ${esc(new Date(a.usage_updated_at).toLocaleString("zh-CN", { hour12: false }))}</div>` : ""}
          </div>
          <div class="pool-card-foot">
            <span class="account-plan" title="订阅套餐">${esc(accountPlanText(a.subscription_plan))}</span>
            <span class="enter">进入使用 ${iconArrow}</span>
          </div>
        </div>`;
      })
      .join("");

    renderPager(totalPages);
  }

  function renderPager(totalPages) {
    if (totalPages <= 1) {
      pagerEl.innerHTML = "";
      return;
    }
    const btn = (label, page, disabled, active) =>
      `<button class="page-btn${active ? " active" : ""}" data-page="${page}"${disabled ? " disabled" : ""}>${label}</button>`;
    let html = btn("上一页", curPage - 1, curPage === 1, false);
    for (let p = 1; p <= totalPages; p++)
      html += btn(p, p, false, p === curPage);
    html += btn("下一页", curPage + 1, curPage === totalPages, false);
    html += `<span class="pager-info">${curPage}/${totalPages} 页</span>`;
    pagerEl.innerHTML = html;
  }

  let poolKey = authToken;
  const keyMask = document.querySelector("#pool-key-mask");
  const keyInput = document.querySelector("#pool-key-input");
  const keySubmit = document.querySelector("#pool-key-submit");
  const keyErr = document.querySelector("#pool-key-err");

  async function apiFetch(url, opts = {}) {
    const headers = Object.assign({}, opts.headers);
    if (poolKey) headers.Authorization = "Bearer " + poolKey;
    const res = await fetch(
      url,
      Object.assign({ cache: "no-store" }, opts, { headers }),
    );
    if (res.status === 401) {
      clearAuth();
      poolKey = "";
      showKeyPrompt("请输入有效的访问密钥");
      throw new Error("unauthorized");
    }
    return res;
  }

  function showKeyPrompt(msg) {
    keyErr.textContent = msg || "";
    keyMask.classList.remove("hidden");
    setTimeout(() => keyInput.focus(), 30);
  }

  async function submitKey() {
    const val = keyInput.value.trim();
    if (!val) {
      keyErr.textContent = "请输入密钥";
      return;
    }
    try {
      const res = await fetch("/api/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ credential: val }),
      });
      if (res.status === 401) {
        keyErr.textContent = "密钥无效";
        return;
      }
      const { role } = await res.json();
      poolKey = val;
      saveAuth(val, role);
      if (role === "admin") {
        boot();
        return;
      }
      keyMask.classList.add("hidden");
      load();
    } catch (e) {
      keyErr.textContent = "网络错误：" + e.message;
    }
  }

  async function load() {
    try {
      const res = await apiFetch("/pool/api/list");
      const data = await res.json();
      accounts = data.accounts || [];
      current = data.current || "";
      render();
    } catch (e) {
      if (e.message !== "unauthorized") countEl.textContent = "（加载失败）";
    }
  }

  async function selectAccount(email) {
    try {
      await apiFetch("/pool/api/select?email=" + encodeURIComponent(email), {
        redirect: "manual",
      });
      window.location.href = "/new";
    } catch (e) {
      if (e.message !== "unauthorized") alert("切换账号失败：" + e.message);
    }
  }

  $pool("#btn-pool-refresh").addEventListener("click", load);
  $pool("#btn-pool-random")
    .addEventListener("click", () => selectAccount(""));
  keySubmit.addEventListener("click", submitKey);
  keyInput.addEventListener("keydown", (e) => {
    if (e.key === "Enter") submitKey();
  });

  listEl.addEventListener("click", (e) => {
    const card = e.target.closest(".pool-card");
    if (!card) return;
    const email = card.dataset.email;
    if (email === current) window.location.href = "/new";
    else selectAccount(email);
  });

  pagerEl.addEventListener("click", (e) => {
    const b = e.target.closest(".page-btn");
    if (!b || b.disabled) return;
    curPage = parseInt(b.dataset.page, 10) || 1;
    render();
  });

  return { load };
}

function resolvePage() {
  if (!authRole || !authToken) return { page: "login", role: "guest" };
  return {
    page: "admin",
    role: authRole,
    initialPage: authRole === "admin" ? "overview" : "pool",
  };
}

function boot() {
  const { page, role, initialPage } = resolvePage();
  document.body.dataset.page = page;
  document.body.dataset.role = role;
  document
    .querySelectorAll(".view")
    .forEach((el) =>
      el.classList.toggle("hidden", !el.classList.contains("view-" + page)),
    );

  if (page === "admin")
    document.title = role === "admin" ? "Claude2API · 数据概览" : "Claude2API · 号池选择";
  else if (page === "login") document.title = "登录 · Claude2API";
  else document.title = "Claude2API · 选择账号";

  if (page === "admin") initAdmin(initialPage, role);
  else if (page === "login") initLogin();
}

async function loadAppVersion() {
  const button = document.querySelector("#app-version");
  const status = document.querySelector("#version-update-status");
  const check = document.querySelector("#version-check-state");
  check.textContent = "检查中…";
  check.classList.remove("is-update");
  try {
    const response = await fetch("/api/version", { cache: "no-store" });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const version = await response.json();
    document.querySelector("#app-version-text").textContent = version.version;
    document.querySelector("#version-update-dot").classList.toggle("hidden", !version.update_available);
    status.classList.toggle("hidden", !version.update_available);
    status.textContent = version.update_available ? `有新版本 ${version.latest_version}` : "";
    document.querySelector("#version-current").textContent = version.version;
    document.querySelector("#version-latest").textContent = version.check_failed ? "暂不可用" : version.latest_version;
    check.textContent = version.check_failed ? "检查失败" : version.update_available ? "有更新" : "未发现更新";
    check.classList.toggle("is-update", version.update_available);
    const detail = version.check_failed ? `当前 ${version.version}，暂时无法检查更新` : version.update_available ? `当前 ${version.version}，可更新至 ${version.latest_version}` : `当前 ${version.version}，未发现新版本`;
    button.title = `${detail}，点击查看更新记录`;
    button.setAttribute("aria-label", `查看版本更新记录，${detail}`);
  } catch {
    button.title = "版本信息暂时无法读取，点击查看更新记录";
    button.setAttribute("aria-label", button.title);
    document.querySelector("#app-version-text").textContent = "版本未知";
    document.querySelector("#version-update-dot").classList.add("hidden");
    document.querySelector("#version-current").textContent = "读取失败";
    document.querySelector("#version-latest").textContent = "暂不可用";
    check.textContent = "检查失败";
    status.classList.add("hidden");
  }
}

async function openVersionHistory() {
  const dialog = document.querySelector("#version-dialog");
  const history = document.querySelector("#version-history");
  history.textContent = "正在读取更新记录…";
  dialog.showModal();
  loadAppVersion();
  try {
    const response = await fetch("/api/changelog", { cache: "no-store" });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const releases = [];
    let kind;
    for (const token of marked.lexer(await response.text())) {
      if (token.type === "heading" && token.depth === 2) {
        const [version, date] = token.text.split(" · ");
        releases.push({ version, date, changes: [] });
      } else if (token.type === "heading" && token.depth === 3) {
        kind = token.text;
      } else if (token.type === "list") {
        releases.at(-1).changes.push(...token.items.map((item) => ({ kind, text: item.text })));
      }
    }
    history.innerHTML = releases.map((release) => `<section class="release-entry">
      <div class="release-head"><h3>${esc(release.version)}</h3>${release.date ? `<time datetime="${esc(release.date)}">${esc(release.date)}</time>` : ""}</div>
      <ul class="release-changes">${release.changes.map((change) => `<li><span class="change-tag" data-kind="${esc(change.kind)}">${esc(change.kind)}</span><span>${esc(change.text)}</span></li>`).join("")}</ul>
    </section>`).join("");
    history.scrollTop = 0;
  } catch {
    history.textContent = "更新记录暂时无法读取，请关闭后重试，或前往 GitHub 查看。";
  }
}

document.querySelector("#app-version").addEventListener("click", openVersionHistory);
document.querySelector("#version-close").addEventListener("click", () => document.querySelector("#version-dialog").close());
document.querySelector("#version-dialog").addEventListener("click", (event) => {
  if (event.target !== event.currentTarget) return;
  const bounds = event.currentTarget.getBoundingClientRect();
  if (event.clientX < bounds.left || event.clientX > bounds.right || event.clientY < bounds.top || event.clientY > bounds.bottom) event.currentTarget.close();
});

boot();
loadAppVersion();
setInterval(() => { if (!document.hidden) loadAppVersion(); }, 60 * 60 * 1000);
