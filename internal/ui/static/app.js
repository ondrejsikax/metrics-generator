// metrics-generator UI. Plain JavaScript, no build step.
"use strict";

const $ = (sel, el = document) => el.querySelector(sel);
const $$ = (sel, el = document) => Array.from(el.querySelectorAll(sel));

const promURL = document.body.dataset.prometheusUrl.replace(/\/$/, "");
const OVERRIDABLE = ["request_rate", "error_rate", "latency_median", "latency_spread"];
const WINDOW = 900; // chart points (15 minutes at 1 tick per second)

let specs = {};
let snapshot = null;
const editingUntil = {}; // knob name -> timestamp; don't overwrite while the user edits

// ---------- helpers ----------

async function api(method, url, body) {
  const res = await fetch(url, {
    method,
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

let toastTimer;
function toast(msg, isError) {
  const el = $("#toast");
  el.textContent = msg;
  el.className = "show" + (isError ? " error" : "");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (el.className = ""), isError ? 5000 : 2000);
}

function decimals(step) {
  const s = String(step);
  return s.includes(".") ? s.split(".")[1].length : 0;
}

function display(sp, v) {
  const d = v / sp.factor;
  const dec = Math.max(decimals(sp.step), Math.abs(d) < 1 && d !== 0 ? 2 : 0);
  return +d.toFixed(dec);
}

function toSlider(sp, v) {
  const d = v / sp.factor;
  if (sp.scale === "log") {
    const lo = Math.log(sp.min / sp.factor), hi = Math.log(sp.slider_max / sp.factor);
    return Math.round((1000 * (Math.log(Math.max(d, sp.min / sp.factor)) - lo)) / (hi - lo));
  }
  return d;
}

function fromSlider(sp, pos) {
  if (sp.scale === "log") {
    const lo = Math.log(sp.min / sp.factor), hi = Math.log(sp.slider_max / sp.factor);
    const d = Math.exp(lo + (pos / 1000) * (hi - lo));
    return +d.toPrecision(2) * sp.factor;
  }
  return pos * sp.factor;
}

function editing(name) {
  return (editingUntil[name] || 0) > Date.now();
}

function remaining(until) {
  const s = Math.max(0, Math.round((new Date(until) - Date.now()) / 1000));
  return s >= 60 ? `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, "0")}s` : `${s}s`;
}

function ramp() {
  return $("#ramp").value;
}

// ---------- knobs ----------

let sendTimers = {};
function sendKnob(name, value, debounce) {
  editingUntil[name] = Date.now() + 1500;
  clearTimeout(sendTimers[name]);
  sendTimers[name] = setTimeout(async () => {
    try {
      const snap = await api("PATCH", "/api/knobs", { values: { [name]: value }, ramp: ramp() });
      if (specs[name].options) editingUntil[name] = 0; // buttons: show the new state at once
      applySnapshot(snap);
    } catch (e) {
      toast(e.message, true);
    }
  }, debounce || 0);
}

function setupKnobs() {
  for (const el of $$(".knob[data-knob]")) {
    const sp = specs[el.dataset.knob];
    if (sp.options) {
      for (const b of $$("button", el)) {
        b.addEventListener("click", () => sendKnob(sp.name, +b.dataset.option));
      }
      continue;
    }
    const range = $("input[type=range]", el);
    const num = $("input.num", el);
    if (sp.scale === "log") {
      Object.assign(range, { min: 0, max: 1000, step: 1 });
    } else {
      Object.assign(range, { min: sp.slider_min / sp.factor, max: sp.slider_max / sp.factor, step: sp.step });
    }
    Object.assign(num, { min: sp.min / sp.factor, max: sp.max / sp.factor, step: "any" });
    range.addEventListener("input", () => {
      const v = fromSlider(sp, +range.value);
      num.value = display(sp, v);
      sendKnob(sp.name, v, 150);
    });
    num.addEventListener("change", () => {
      if (num.value === "") return;
      const v = +num.value * sp.factor;
      range.value = toSlider(sp, v);
      sendKnob(sp.name, v);
    });
    num.addEventListener("focus", () => (editingUntil[sp.name] = Date.now() + 60000));
    num.addEventListener("blur", () => (editingUntil[sp.name] = Date.now() + 1500));
  }
}

function applySnapshot(s) {
  snapshot = s;
  for (const el of $$(".knob[data-knob]")) {
    const sp = specs[el.dataset.knob];
    const v = s.values[sp.name];
    if (!editing(sp.name)) {
      if (sp.options) {
        for (const b of $$("button", el)) b.classList.toggle("active", +b.dataset.option === v);
      } else {
        $("input[type=range]", el).value = toSlider(sp, v);
        $("input.num", el).value = display(sp, v);
      }
    }
    const badges = [];
    const owner = s.owners[sp.name];
    if (owner) badges.push(`<span class="badge preset">preset: ${owner}</span>`);
    const r = s.ramps[sp.name];
    if (r) badges.push(`<span class="badge ramp">→ ${display(sp, r.to)} ${sp.unit} in ${remaining(r.ends_at)}</span>`);
    const n = Object.values(s.overrides).filter((o) => sp.name in o).length;
    if (n) badges.push(`<span class="badge">${n} path override${n > 1 ? "s" : ""}</span>`);
    const html = badges.join("");
    const b = $(".badges", el);
    if (b.innerHTML !== html) b.innerHTML = html;
    el.classList.toggle("owned", !!owner);
  }
  const td = s.values.target_down;
  const status = $("#target-status");
  status.textContent = td === 0 ? "target up" : `target down (${specs.target_down.options[td]})`;
  status.classList.toggle("down", td !== 0);
  renderPaths();
  updatePathSelects();
}

// ---------- paths and per-path overrides ----------

let pathsKey = "";
function renderPaths() {
  const tbody = $("#paths");
  if (tbody.contains(document.activeElement)) return;
  const key = JSON.stringify([snapshot.paths, snapshot.overrides, snapshot.owners, snapshot.values.request_rate,
    snapshot.values.error_rate, snapshot.values.latency_median, snapshot.values.latency_spread]);
  if (key === pathsKey) return;
  pathsKey = key;
  tbody.innerHTML = "";
  for (const path of snapshot.paths) {
    const tr = document.createElement("tr");
    const th = document.createElement("th");
    th.textContent = path;
    tr.appendChild(th);
    const ov = snapshot.overrides[path] || {};
    for (const name of OVERRIDABLE) {
      const sp = specs[name];
      let inherited = snapshot.values[name];
      if (name === "request_rate") inherited /= snapshot.paths.length;
      const td = document.createElement("td");
      const input = document.createElement("input");
      Object.assign(input, { type: "number", step: "any", min: sp.min / sp.factor, max: sp.max / sp.factor });
      input.placeholder = display(sp, inherited);
      if (name in ov) input.value = display(sp, ov[name]);
      const owner = snapshot.owners[`${name}@${path}`];
      if (owner) {
        td.classList.add("owned");
        td.title = `controlled by preset ${owner}`;
      }
      input.addEventListener("change", async () => {
        const v = input.value === "" ? null : +input.value * sp.factor;
        try {
          applySnapshot(await api("PATCH", "/api/knobs", { overrides: { [path]: { [name]: v } }, ramp: ramp() }));
        } catch (e) {
          toast(e.message, true);
        }
      });
      td.appendChild(input);
      tr.appendChild(td);
    }
    const td = document.createElement("td");
    const rm = document.createElement("button");
    Object.assign(rm, { type: "button", className: "link danger", textContent: "remove", title: `Remove ${path}` });
    rm.disabled = snapshot.paths.length === 1;
    rm.addEventListener("click", async () => {
      try {
        applySnapshot(await api("PATCH", "/api/knobs", { paths: snapshot.paths.filter((p) => p !== path) }));
      } catch (e) {
        toast(e.message, true);
      }
    });
    td.appendChild(rm);
    tr.appendChild(td);
    tbody.appendChild(tr);
  }
}

$("#add-path").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const input = ev.target.elements.path;
  try {
    applySnapshot(await api("PATCH", "/api/knobs", { paths: [...snapshot.paths, input.value.trim()] }));
    input.value = "";
  } catch (e) {
    toast(e.message, true);
  }
});

function updatePathSelects() {
  for (const sel of $$("select[data-kind=path]")) {
    const want = ["", ...snapshot.paths];
    const have = Array.from(sel.options).map((o) => o.value);
    if (JSON.stringify(want) === JSON.stringify(have)) continue;
    const cur = sel.value;
    while (sel.options.length > 1) sel.remove(1);
    for (const p of snapshot.paths) sel.add(new Option(p, p));
    sel.value = snapshot.paths.includes(cur) ? cur : "";
  }
}

// ---------- presets ----------

function setupPresets() {
  for (const card of $$(".preset")) {
    const name = card.dataset.preset;
    const form = $("form", card);
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const params = {};
      let duration;
      for (const el of form.elements) {
        if (!el.name) continue;
        const kind = el.dataset.kind;
        if (kind === "number") params[el.name] = +el.value;
        else if (kind === "duration") duration = el.value.trim() === "0" ? "0s" : el.value.trim();
        else params[el.name] = el.value;
      }
      try {
        renderPresets(await api("POST", `/api/presets/${name}/start`, { duration, params }));
        applySnapshot(await api("GET", "/api/knobs"));
        toast(`${$("h3", card).textContent} started`);
      } catch (e) {
        toast(e.message, true);
      }
    });
    const stop = $(".stop", card);
    if (stop) {
      stop.addEventListener("click", async () => {
        try {
          renderPresets(await api("POST", `/api/presets/${name}/stop`));
          applySnapshot(await api("GET", "/api/knobs"));
        } catch (e) {
          toast(e.message, true);
        }
      });
    }
  }
}

function renderPresets(list) {
  for (const p of list) {
    const card = $(`.preset[data-preset="${p.name}"]`);
    if (!card) continue;
    const st = p.status;
    card.classList.toggle("running", st.running);
    const stop = $(".stop", card);
    if (stop) stop.disabled = !st.running;
    let text = "";
    if (st.running) {
      text = st.ends ? `running · ${remaining(st.ends)} left` : "running until stopped";
      if (st.controls && st.controls.length) text += ` · controls ${st.controls.join(", ")}`;
    }
    $(".status", card).textContent = text;
  }
}

// ---------- queries ----------

for (const a of $$("a.prom")) {
  a.href = `${promURL}/graph?g0.expr=${encodeURIComponent(a.dataset.expr)}&g0.tab=0&g0.range_input=15m`;
}
for (const b of $$("button.copy")) {
  b.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(b.dataset.expr);
      toast("Copied");
    } catch {
      toast("Copy failed: select the query and copy it by hand", true);
    }
  });
}

// ---------- header actions ----------

$("#reset").addEventListener("click", async () => {
  try {
    applySnapshot(await api("POST", "/api/knobs/reset"));
    renderPresets(await api("GET", "/api/presets"));
    toast("Knobs reset to defaults");
  } catch (e) {
    toast(e.message, true);
  }
});

$("#restart").addEventListener("click", async () => {
  try {
    await api("POST", "/api/restart");
    applySnapshot(await api("GET", "/api/knobs"));
    toast("Process restarted: counters reset");
  } catch (e) {
    toast(e.message, true);
  }
});

// ---------- charts ----------

const css = (name) => getComputedStyle(document.documentElement).getPropertyValue(name).trim();

const chartDefs = [
  { id: "chart-rate", title: "Requests", unit: "req/s", series: [{ label: "req/s", key: "request_rate", color: "--c1" }] },
  { id: "chart-errors", title: "Error ratio", unit: "%", series: [{ label: "5xx %", key: "error_ratio", scale: 100, color: "--c-bad" }] },
  {
    id: "chart-latency", title: "Latency", unit: "ms", log: true,
    series: [
      { label: "p50", key: "p50", scale: 1000, color: "--c2" },
      { label: "p95", key: "p95", scale: 1000, color: "--c3" },
      { label: "p99", key: "p99", scale: 1000, color: "--c-bad" },
    ],
  },
  { id: "chart-inflight", title: "In flight", unit: "requests", series: [{ label: "in flight", key: "in_flight", color: "--c4" }] },
  { id: "chart-queue", title: "Queue depth", unit: "jobs", series: [{ label: "jobs", key: "queue", color: "--c5" }] },
  { id: "chart-memory", title: "Memory", unit: "MiB", series: [{ label: "MiB", key: "memory", scale: 1 / 1048576, color: "--c6" }] },
  { id: "chart-disk", title: "Disk free", unit: "GiB", series: [{ label: "GiB", key: "disk_free", scale: 1 / 1073741824, color: "--c1" }] },
];

const charts = [];
const data = { t: [] };
let lastT = 0;

function fmtNum(v) {
  if (v == null) return "–";
  const a = Math.abs(v);
  if (a === 0) return "0";
  if (a >= 1e6) return +(v / 1e6).toFixed(1) + "M";
  if (a >= 1e4) return +(v / 1e3).toFixed(1) + "k";
  return a >= 100 ? v.toFixed(0) : a >= 10 ? String(+v.toFixed(1)) : String(+v.toFixed(2));
}

function makeCharts() {
  const axis = { stroke: css("--muted"), grid: { stroke: css("--grid"), width: 1 }, ticks: { stroke: css("--grid"), width: 1 } };
  for (const def of chartDefs) {
    const el = document.getElementById(def.id);
    for (const s of def.series) data[s.key] = data[s.key] || [];
    const opts = {
      title: `${def.title} (${def.unit})`,
      width: el.clientWidth,
      height: 130,
      legend: { show: def.series.length > 1 },
      cursor: { drag: { x: false, y: false } },
      scales: { x: { time: true }, y: def.log ? { distr: 3 } : { range: (u, min, max) => [Math.min(0, min), Math.max(max * 1.1, 1)] } },
      axes: [{ ...axis }, { ...axis, size: 56, values: (u, vals) => vals.map(fmtNum) }],
      series: [{}, ...def.series.map((s) => ({ label: s.label, stroke: css(s.color), width: 1.5, spanGaps: false, value: (u, v) => fmtNum(v) }))],
    };
    const chart = new uPlot(opts, [[], ...def.series.map(() => [])], el);
    charts.push({ def, chart, el });
  }
  new ResizeObserver(() => {
    for (const c of charts) c.chart.setSize({ width: c.el.clientWidth, height: 130 });
  }).observe($(".charts"));
}

function updateCharts() {
  for (const { def, chart } of charts) {
    chart.setData([data.t, ...def.series.map((s) => data[s.key])]);
  }
}

async function pollState() {
  try {
    const { points } = await api("GET", `/api/state?since=${lastT}`);
    if (points.length) {
      for (const p of points) {
        data.t.push(p.t / 1000);
        for (const def of chartDefs) {
          for (const s of def.series) {
            const v = p[s.key];
            data[s.key].push(v == null ? null : v * (s.scale || 1));
          }
        }
      }
      lastT = points[points.length - 1].t;
      const extra = data.t.length - WINDOW;
      if (extra > 0) for (const k in data) data[k].splice(0, extra);
      updateCharts();
    }
  } catch (e) {
    // the server may be restarting; try again on the next poll
  }
}

// ---------- start ----------

async function pollKnobs() {
  try {
    applySnapshot(await api("GET", "/api/knobs"));
  } catch (e) {}
}

async function pollPresets() {
  try {
    renderPresets(await api("GET", "/api/presets"));
  } catch (e) {}
}

(async function main() {
  const k = await api("GET", "/api/knobs");
  for (const sp of k.specs) specs[sp.name] = sp;
  setupKnobs();
  setupPresets();
  applySnapshot(k);
  renderPresets(await api("GET", "/api/presets"));
  makeCharts();
  await pollState();
  setInterval(pollState, 1000);
  setInterval(pollKnobs, 1000);
  setInterval(pollPresets, 1000);
})().catch((e) => toast(`Failed to load: ${e.message}`, true));
