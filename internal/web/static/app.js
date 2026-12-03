// pix-collect dashboard. No framework: the server sends state snapshots and
// a live feed over SSE; this file renders them and keeps DOM nodes stable so
// CSS transitions can do their job.

const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;

let state = null;
let openInvoice = null;
let feedTab = "event";
const feed = { event: [], api: [], hook: [] };
const lastStatus = new Map();
let firstRows = true;

// ---------- formatting

const brl = (cents) => {
  const v = Math.round(cents);
  const sign = v < 0 ? "-" : "";
  const a = Math.abs(v);
  const whole = Math.floor(a / 100).toString().replace(/\B(?=(\d{3})+(?!\d))/g, ".");
  return `${sign}R$ ${whole},${String(a % 100).padStart(2, "0")}`;
};
const toCents = (n) => Math.round(Number(n) * 100);
const time = (iso) => new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const label = (s) => String(s ?? "").replaceAll("_", " ");

// ---------- server calls

async function api(path, opts = {}) {
  const res = await fetch(path, opts);
  if (!res.ok) {
    let msg = res.statusText;
    try { msg = (await res.json()).error || msg; } catch {}
    throw new Error(msg);
  }
  return res.status === 204 || res.status === 202 ? null : res.json();
}
const post = (path, body) =>
  api(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined });

let refreshTimer = 0;
function refresh() {
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(async () => render(await api("api/state")), 60);
}

// ---------- live stream

let dropped = false; // the stream broke; resync once it is back

function connect() {
  const es = new EventSource("api/stream");
  es.onmessage = (m) => {
    const item = JSON.parse(m.data);
    switch (item.kind) {
      case "state": refresh(); break;
      case "toast": toast(item.text, item.tone); break;
      case "tick": pulsePolling(item); break;
      case "event": case "api": case "hook": addFeed(item); break;
    }
  };
  // A session that timed out ends the stream; on reconnect the server has a
  // fresh one, so pull its state instead of showing the old screen.
  es.onopen = () => { if (dropped) refresh(); dropped = false; };
  es.onerror = () => { es.close(); dropped = true; setTimeout(connect, 1500); };
}

// ---------- render

function render(s) {
  const prev = state;
  state = s;

  $("#autoplay").checked = s.autoplay;
  $("#crash").disabled = !(s.stage === "polling" || s.stage === "done");

  // Panels for each stage.
  $("#empty").hidden = s.stage !== "load";
  $("#ready").hidden = s.stage !== "ready";
  $("#table-wrap").hidden = s.stage === "load" || s.stage === "ready";
  $("#recon").hidden = !s.rows || s.rows.length === 0;

  if (s.stage === "ready") renderReady(s);
  renderPipeline(s);
  renderKPIs(s, prev);
  if (s.stage !== "load" && s.stage !== "ready") renderRows(s);
  renderRecon(s);

  if (!prev || (prev.stage !== s.stage && s.stage === "load")) hydrateFeed(s.feed || []);
  if (openInvoice) renderDrawer();
}

function renderReady(s) {
  const n = s.invoices.length;
  $("#valid-count").textContent = n;
  $("#collect-count").textContent = n;
  $("#source").textContent = `${s.source === "sample" ? "Sample export" : s.source} · ${n + s.rejected.length} rows read, ${s.rejected.length} stopped before reaching the API`;
  const rej = $("#rejected");
  rej.innerHTML = s.rejected.length
    ? `<div class="rej-title">Rejected rows (never sent)</div>` +
      s.rejected.map((r) => `<div class="rej"><span class="k">${esc(r.Number || "—")} · line ${r.Line}</span><span class="r">${esc(r.Reasons.join("; "))}</span></div>`).join("")
    : "";
}

function renderPipeline(s) {
  const c = s.counts || {};
  const total = s.invoices?.length || 0;
  const charges = c.charges || 0;
  const delivered = c.delivered || 0;
  const open = (c.still_open || 0) + (c.under_review || 0);
  const final = charges - open;
  const st = {
    load: s.stage !== "load",
    charges: charges > 0,
    delivered: delivered > 0,
    polling: s.stage === "done" || (charges > 0 && open === 0),
    reconciled: charges > 0 && open === 0,
  };
  const live = {
    charges: s.stage === "collecting",
    polling: s.polling,
  };
  $$(".stage").forEach((el) => {
    const k = el.dataset.stage;
    el.classList.toggle("on", !!st[k] && !live[k]);
    el.classList.toggle("live", !!live[k]);
  });
  const links = $$(".link");
  const order = ["load", "charges", "delivered", "polling", "reconciled"];
  links.forEach((l, i) => l.classList.toggle("on", !!st[order[i + 1]] || !!live[order[i + 1]]));

  const small = (k, txt) => { $(`[data-k="${k}"]`).textContent = txt; };
  if (s.stage !== "load") small("rows", `${total} valid · ${s.rejected.length} rejected`);
  else small("rows", "waiting for a CSV");
  small("charges", charges ? `${charges} of ${total} created` : "mock Jeeves API");
  small("delivered", delivered ? `${delivered} sent (mock)` : "email or WhatsApp");
  small("polling", s.polling ? `${open} open · checking` : charges ? `${final} final · ${open} open` : "no Pix webhook yet");
  small("reconciled", charges ? `${c.matched || 0} matched · ${c.attention || 0} flagged` : "reconciled CSV");
}

function pulsePolling(t) {
  const el = $('[data-stage="polling"] small');
  if (el && state?.polling) el.textContent = `${t.open} open · checked ${t.checked}`;
}

const shown = { invoiced: 0, collected: 0, open: 0 };
const tweenToken = {};
function renderKPIs(s) {
  const t = s.totals || {};
  for (const k of ["invoiced", "collected", "open"]) tween($(`[data-money="${k}"]`), shown, k, t[k] ? toCents(t[k]) : 0);
  const att = s.counts?.attention || 0;
  $('[data-count="attention"]').textContent = att;
  $('[data-count="attention"]').closest(".kpi").classList.toggle("has", att > 0);
  const ratio = t.invoiced ? Math.min(1, toCents(t.collected || 0) / toCents(t.invoiced)) : 0;
  $("#collected-bar").style.transform = `scaleX(${ratio})`;
}

// Counts from whatever is on screen now, so an interrupted tween picks up
// where it was instead of jumping.
function tween(el, shownValues, key, to) {
  const from = shownValues[key];
  const token = (tweenToken[key] = (tweenToken[key] || 0) + 1);
  if (from === to || reduceMotion) { shownValues[key] = to; el.textContent = brl(to); return; }
  const start = performance.now(), dur = 650;
  const ease = (x) => 1 - Math.pow(1 - x, 4);
  const step = (now) => {
    if (tweenToken[key] !== token) return;
    const p = Math.min(1, (now - start) / dur);
    shownValues[key] = p === 1 ? to : from + (to - from) * ease(p);
    el.textContent = brl(shownValues[key]);
    if (p < 1) requestAnimationFrame(step);
  };
  requestAnimationFrame(step);
}

function progress(inv) {
  const s = inv.status;
  const created = !!inv.chargeId, sent = inv.delivered;
  let last = "";
  if (s === "paid") last = "on";
  else if (s === "under_review") last = "mid";
  else if (s === "expired" || s === "canceled") last = "bad";
  return `<span class="steps" aria-label="created, sent, settled"><i class="${created ? "on" : ""}"></i><i class="${sent ? "on" : ""}"></i><i class="${last}"></i></span>`;
}

function statusPill(inv) {
  if (!inv.chargeId) return `<span class="pill" data-s="pending">${state.stage === "collecting" ? "creating…" : "not created"}</span>`;
  const row = state.rows?.find((r) => r.invoiceNumber === inv.number);
  const flag = row?.result === "amount_mismatch" ? `<span class="pill flag" data-s="amount_mismatch" title="${esc(row.notes)}">amount ≠</span>` : "";
  return `<span class="pill" data-s="${inv.status}">${label(inv.status)}</span>${flag}`;
}

function renderRows(s) {
  const body = $("#rows");
  const seen = new Set();
  s.invoices.forEach((inv, i) => {
    seen.add(inv.number);
    let tr = body.querySelector(`tr[data-n="${CSS.escape(inv.number)}"]`);
    if (!tr) {
      tr = document.createElement("tr");
      tr.dataset.n = inv.number;
      tr.tabIndex = 0;
      if (!reduceMotion) {
        tr.classList.add("enter");
        tr.style.animationDelay = firstRows ? `${i * 40}ms` : "0ms";
      }
      tr.addEventListener("click", () => openDrawer(inv.number));
      tr.addEventListener("keydown", (e) => { if (e.key === "Enter") openDrawer(inv.number); });
      body.appendChild(tr);
    }
    const html = `
      <td><span class="inv-no">${esc(inv.number)}</span>${inv.externalId && inv.externalId !== inv.number ? `<span class="inv-ext">${esc(inv.externalId)}</span>` : ""}</td>
      <td class="payer"><b>${esc(inv.payer)}</b><span>${inv.channel === "whatsapp" ? "WhatsApp" : "Email"} · ${esc(inv.entity || "no entity")}</span></td>
      <td class="num">${esc(inv.amountDisplay)}</td>
      <td>${statusPill(inv)}</td>
      <td>${progress(inv)}</td>
      <td class="num"><svg class="chev" viewBox="0 0 20 20" aria-hidden="true"><path d="m8 5 5 5-5 5"/></svg></td>`;
    if (tr.dataset.html !== html) {
      tr.innerHTML = html;
      tr.dataset.html = html;
    }
    const prev = lastStatus.get(inv.number);
    if (prev && prev !== inv.status && inv.status === "paid" && !reduceMotion) {
      tr.classList.remove("flash");
      void tr.offsetWidth;
      tr.classList.add("flash");
    }
    lastStatus.set(inv.number, inv.status);
  });
  $$("tr[data-n]", body).forEach((tr) => { if (!seen.has(tr.dataset.n)) tr.remove(); });
  if (s.invoices.length) firstRows = false;
}

function renderRecon(s) {
  if (!s.rows?.length) return;
  $("#recon-rows").innerHTML = s.rows.map((r) => `
    <tr>
      <td class="mono">${esc(r.invoiceNumber)}</td>
      <td class="mono">${esc(r.externalId)}</td>
      <td class="num">${brl(toCents(r.invoiceAmount))}</td>
      <td class="num">${r.paidAmount != null ? brl(toCents(r.paidAmount)) : "—"}</td>
      <td><span class="pill" data-s="${r.result}">${label(r.result)}</span></td>
      <td class="mono">${esc(r.endToEndId || r.notes || "")}</td>
    </tr>`).join("");
  $("#ledger").innerHTML = (s.ledger || []).map((e) => `
    <div class="ent">
      <b>${esc(e.entity)}</b>
      <div class="row"><span>Collected</span><span>${brl(toCents(e.collected))}</span></div>
      <div class="row"><span>Open</span><span>${brl(toCents(e.open))}</span></div>
      <div class="row"><span>Lost / flagged</span><span>${brl(toCents(e.lost))} · ${e.flagged}</span></div>
    </div>`).join("");
}

// ---------- feed

function describe(item) {
  if (item.kind === "event") {
    const e = item.event;
    const ico = { "pix.charge.paid": "g", "pix.charge.under_review": "a", "pix.charge.review_rejected": "a", "pix.charge.expired": "r", "pix.charge.canceled": "r", "pix.charge.created": "b", "pix.charge.delivered": "t", "pix.charge.reissued": "b" }[e.type] || "";
    let d = e.detail || "";
    if (e.paymentDetails) d = `${brl(toCents(e.paymentDetails.paidAmount))} from ${e.paymentDetails.payerBank} · ${e.paymentDetails.endToEndId}`;
    return { ico, title: `${e.invoiceNumber}  ${e.type}`, detail: d };
  }
  if (item.kind === "api") {
    const cls = `s${String(item.status)[0]}`;
    return { ico: item.status >= 500 ? "r" : item.status >= 400 ? "a" : "", title: `<span class="code ${cls}">${item.status}</span> ${item.method} ${item.path.replace(/[0-9a-f-]{36}/, (m) => m.slice(0, 8) + "…")}`, detail: item.note, raw: true };
  }
  return {
    ico: item.verified ? "g" : "r",
    title: `${item.verified ? "✓ verified" : "✗ rejected"} · ${item.type || "unknown"}`,
    detail: item.verified ? `${item.invoice} · ${item.status} · ${item.id}` : `${item.status} ${item.error}`,
  };
}

function feedItem(item) {
  const d = describe(item);
  const li = document.createElement("li");
  li.innerHTML = `<span class="ico ${d.ico}"></span><span class="t">${d.raw ? d.title : esc(d.title)}</span><span class="w">${time(item.at)}</span>${d.detail ? `<span class="d">${esc(d.detail)}</span>` : ""}`;
  return li;
}

function addFeed(item) {
  feed[item.kind].push(item);
  $(`#n-${item.kind}`).textContent = feed[item.kind].length;
  if (item.kind === feedTab) {
    const list = $("#feed");
    $(".feed-empty", list)?.remove();
    list.prepend(feedItem(item));
    while (list.children.length > 200) list.lastChild.remove();
  }
}

function hydrateFeed(items) {
  feed.event = []; feed.api = []; feed.hook = [];
  items.forEach((it) => feed[it.kind]?.push(it));
  for (const k of Object.keys(feed)) $(`#n-${k}`).textContent = feed[k].length;
  drawFeed();
}

function drawFeed() {
  const list = $("#feed");
  list.innerHTML = "";
  const items = feed[feedTab].slice(-200).reverse();
  if (!items.length) {
    list.innerHTML = `<li class="feed-empty">${{ event: "Events appear as charges change.", api: "No requests yet.", hook: "Signed deliveries land here." }[feedTab]}</li>`;
    return;
  }
  const frag = document.createDocumentFragment();
  items.forEach((it) => frag.appendChild(feedItem(it)));
  list.appendChild(frag);
}

$$(".tab").forEach((t) => t.addEventListener("click", () => {
  feedTab = t.dataset.feed;
  $$(".tab").forEach((x) => x.classList.toggle("on", x === t));
  $$(".feed-note").forEach((n) => (n.hidden = n.dataset.note !== feedTab));
  drawFeed();
}));

// ---------- drawer

function openDrawer(number) {
  openInvoice = number;
  renderDrawer();
  const d = $("#drawer"), scrim = $("#scrim");
  scrim.hidden = false;
  d.setAttribute("aria-hidden", "false");
  requestAnimationFrame(() => { scrim.classList.add("on"); d.classList.add("on"); });
  $("#d-close").focus({ preventScroll: true });
}

function closeDrawer() {
  const d = $("#drawer"), scrim = $("#scrim");
  d.classList.remove("on");
  scrim.classList.remove("on");
  d.setAttribute("aria-hidden", "true");
  const n = openInvoice;
  openInvoice = null;
  setTimeout(() => { if (!openInvoice) scrim.hidden = true; }, 260);
  if (n) $(`tr[data-n="${CSS.escape(n)}"]`)?.focus({ preventScroll: true });
}

$("#d-close").addEventListener("click", closeDrawer);
$("#scrim").addEventListener("click", closeDrawer);
document.addEventListener("keydown", (e) => { if (e.key === "Escape" && openInvoice) closeDrawer(); });

let drawerKey = "";
function renderDrawer() {
  const inv = state?.invoices.find((i) => i.number === openInvoice);
  if (!inv) return;
  $("#d-sub").textContent = `${inv.payer} · ${inv.personType === "legal" ? "CNPJ" : "CPF"} ${inv.document}`;
  $("#d-title").innerHTML = `${esc(inv.number)} <span class="pill" data-s="${inv.status || "pending"}">${label(inv.status || "not created")}</span>`;

  // Rebuild only when something the drawer shows changed, so a focused input
  // or an open <details> survives background refreshes.
  const key = JSON.stringify([inv.status, inv.chargeId, inv.delivered, inv.message, inv.paymentDetails, inv.notes, feed.event.length]);
  if (key === drawerKey) return;
  drawerKey = key;

  const body = $("#d-body");
  const openDetails = $("details.json", body)?.open;
  const draft = $("#amount", body)?.value;

  const msg = inv.message
    ? inv.channel === "whatsapp"
      ? `<div class="phone"><div class="to">Mock WhatsApp to ${esc(inv.notifyTo)} · not sent</div><div class="bubble wa"><img src="api/qr/${encodeURIComponent(inv.number)}?v=${encodeURIComponent(inv.chargeId)}" alt="Pix QR code (sample, not payable)">${esc(inv.message)}<span class="time">now ✓✓</span></div></div>`
      : `<div class="mail"><div class="mh"><span><b>To</b> ${esc(inv.notifyTo)} <em class="muted">(mock, not sent)</em></span><span><b>Subject</b> Invoice ${esc(inv.number)}: pay ${esc(inv.amountDisplay)} with Pix</span></div><div class="mb"><img src="api/qr/${encodeURIComponent(inv.number)}?v=${encodeURIComponent(inv.chargeId)}" alt="Pix QR code (sample, not payable)">${esc(inv.message)}</div></div>`
    : `<p class="muted">Nothing delivered yet.</p>`;

  const st = inv.status;
  const can = (a) => ({
    pay: st === "active" || st === "under_review",
    review: st === "active",
    reject: st === "under_review",
    expire: st === "active",
    underpay: st === "active",
  })[a];
  const btn = (a, text, tone = "") => `<button class="btn small ${tone}" data-sim="${a}" ${can(a) ? "" : "disabled"}>${text}</button>`;

  const events = feed.event.filter((x) => x.event.invoiceNumber === inv.number);
  const pd = inv.paymentDetails;

  body.innerHTML = `
    <section class="d-sec">
      <h3>What the payer received</h3>
      ${msg}
      ${inv.pixCopyPaste ? `<button class="copy" id="copy" title="Copy the Pix copia e cola code"><code>${esc(inv.pixCopyPaste)}</code><span class="lbl"><span class="idle">Copy</span><span class="done">Copied</span></span></button>` : ""}
    </section>

    <section class="d-sec">
      <h3>Play the payer and the bank</h3>
      <div class="actions">
        ${btn("pay", "Payer pays", "good")}
        ${btn("review", "Bank holds for review", "warn")}
        ${btn("reject", "Review rejected", "warn")}
        ${btn("expire", "Let it expire", "danger")}
        ${btn("underpay", "Pays 90% (defensive)", "danger")}
      </div>
      <p class="hint">These change the mock API only. The kit finds out on its next poll, the same way it would in production.</p>
      <div class="reissue">
        <input id="amount" inputmode="decimal" placeholder="New amount, e.g. 590.00" aria-label="New amount" ${st === "paid" || st === "under_review" ? "disabled" : ""}>
        <button class="btn small" id="do-reissue" ${st === "paid" || st === "under_review" ? "disabled" : ""}>Cancel &amp; reissue</button>
      </div>
      <p class="hint">A Pix charge can't be edited. The kit cancels it and issues a new one as ${esc(inv.number)}-v${(inv.version || 1) + 1}.</p>
    </section>

    <section class="d-sec">
      <h3>Charge</h3>
      <dl class="kv">
        <dt>externalId</dt><dd class="mono">${esc(inv.externalId || "—")}</dd>
        <dt>charge id</dt><dd class="mono">${esc(inv.chargeId || "—")}</dd>
        <dt>amount</dt><dd>${esc(inv.amountDisplay)}</dd>
        <dt>payable until</dt><dd>${esc(inv.payableUntil || "—")} <span class="muted small">(end of day, Brasília)</span></dd>
        ${pd ? `<dt>paid</dt><dd>${brl(toCents(pd.paidAmount))} at ${esc(pd.paidAt)}</dd><dt>endToEndId</dt><dd class="mono">${esc(pd.endToEndId)}</dd><dt>payer bank</dt><dd>${esc(pd.payerBank)}</dd>` : ""}
        ${inv.superseded?.length ? `<dt>replaced</dt><dd class="mono">${inv.superseded.map(esc).join("<br>")}</dd>` : ""}
      </dl>
      ${inv.charge ? `<details class="json" ${openDetails ? "open" : ""}><summary>API response</summary><pre>${esc(JSON.stringify({ ...inv.charge, qrCodeImage: inv.charge.qrCodeImage ? "/9j/4AAQ… (base64 JPEG)" : null }, null, 2))}</pre></details>` : ""}
    </section>

    <section class="d-sec">
      <h3>Kit events</h3>
      ${events.length ? `<ol class="timeline">${events.map((x) => `<li><span class="t">${esc(x.event.type)}</span> <span class="muted small">${time(x.at)}</span><div class="d">${esc(x.event.detail || "")}</div></li>`).join("")}</ol>` : `<p class="muted">None yet.</p>`}
    </section>`;

  if (draft) $("#amount", body).value = draft;

  $("#copy", body)?.addEventListener("click", async (e) => {
    const b = e.currentTarget;
    try { await navigator.clipboard.writeText(inv.pixCopyPaste); } catch {}
    b.classList.add("copied");
    setTimeout(() => b.classList.remove("copied"), 1400);
  });
  $$("[data-sim]", body).forEach((b) => b.addEventListener("click", async () => {
    b.disabled = true;
    try {
      await post(`api/invoices/${encodeURIComponent(inv.number)}/simulate`, { action: b.dataset.sim });
      toast(`Mock API updated. Waiting for the next poll to notice…`);
    } catch (err) { toast(err.message, "bad"); b.disabled = false; }
  }));
  $("#do-reissue", body)?.addEventListener("click", reissue);
  $("#amount", body)?.addEventListener("keydown", (e) => { if (e.key === "Enter") reissue(); });

  async function reissue() {
    const amount = $("#amount", body).value.trim();
    try {
      await post(`api/invoices/${encodeURIComponent(inv.number)}/reissue`, { amount });
      toast(`${inv.number} canceled and reissued${amount ? ` for R$ ${amount}` : ""}`);
    } catch (err) { toast(err.message, "bad"); }
  }
}

// ---------- toasts

function toast(text, tone = "") {
  const el = document.createElement("div");
  el.className = `toast ${tone}`;
  el.innerHTML = `<span class="ico"></span><span>${esc(text)}</span>`;
  $("#toasts").appendChild(el);
  setTimeout(() => { el.classList.add("out"); setTimeout(() => el.remove(), 200); }, 3200);
}

// ---------- actions

async function load(file) {
  const fd = new FormData();
  if (file) fd.append("file", file);
  try {
    firstRows = true;
    lastStatus.clear();
    render(await api("api/load", { method: "POST", body: fd }));
    hydrateFeed([]);
  } catch (err) { toast(err.message, "bad"); }
}

$("#use-sample").addEventListener("click", (e) => { e.stopPropagation(); load(); });
const drop = $("#drop");
drop.addEventListener("click", () => $("#file").click());
drop.addEventListener("keydown", (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); $("#file").click(); } });
$("#file").addEventListener("change", (e) => e.target.files[0] && load(e.target.files[0]));
["dragenter", "dragover"].forEach((t) => drop.addEventListener(t, (e) => { e.preventDefault(); drop.classList.add("over"); }));
["dragleave", "drop"].forEach((t) => drop.addEventListener(t, (e) => { e.preventDefault(); drop.classList.remove("over"); }));
drop.addEventListener("drop", (e) => e.dataTransfer.files[0] && load(e.dataTransfer.files[0]));

$("#collect").addEventListener("click", async (e) => {
  const b = e.currentTarget; // null once the handler awaits
  b.disabled = true;
  try { await post("api/charges"); } catch (err) { toast(err.message, "bad"); }
  b.disabled = false;
});
$("#crash").addEventListener("click", async () => {
  try {
    await post("api/crash");
    toast("Local state wiped. Rerunning the same file…");
    feedTab = "api";
    $$(".tab").forEach((x) => x.classList.toggle("on", x.dataset.feed === "api"));
    $$(".feed-note").forEach((n) => (n.hidden = n.dataset.note !== "api"));
    drawFeed();
  } catch (err) { toast(err.message, "bad"); }
});
$("#reset").addEventListener("click", async () => {
  closeDrawer();
  firstRows = true;
  lastStatus.clear();
  $("#rows").innerHTML = "";
  render(await post("api/reset"));
  hydrateFeed([]);
});
$("#autoplay").addEventListener("change", (e) => post("api/autoplay", { On: e.target.checked }));
$("#forge").addEventListener("click", async () => {
  try { await post("api/forge"); } catch (err) { toast(err.message, "bad"); }
});

// ---------- boot

render(await api("api/state"));
connect();
