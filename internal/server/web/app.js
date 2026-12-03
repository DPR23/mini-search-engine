// minisearch web UI. Plain JavaScript, no build step. All server text is
// inserted with textContent, never innerHTML, so results cannot inject HTML.
"use strict";

const $ = (id) => document.getElementById(id);
const input = $("q");
const list = $("suggestions");
const PAGE_SIZE = 10;
let state = { q: "", page: 1 };
let active = -1;
let suggestTimer = null;
let suggestSeq = 0;

function el(tag, props = {}, children = []) {
  const node = Object.assign(document.createElement(tag), props);
  for (const c of children) node.append(c);
  return node;
}

async function getJSON(url) {
  const res = await fetch(url);
  if (!res.ok) throw new Error((await res.json()).error || res.statusText);
  return res.json();
}

// ---------- search ----------

async function search(q, page = 1, push = true) {
  q = q.trim();
  if (!q) return;
  state = { q, page };
  input.value = q;
  hideSuggestions();
  if (push) history.pushState(state, "", `/?q=${encodeURIComponent(q)}&page=${page}`);
  document.title = `${q} – minisearch`;
  try {
    render(await getJSON(`/api/search?q=${encodeURIComponent(q)}&page=${page}&size=${PAGE_SIZE}`));
  } catch (err) {
    renderError(err.message);
  }
}

function render(data) {
  $("intro").hidden = true;
  const meta = $("meta");
  meta.hidden = false;
  const from = (data.page - 1) * data.page_size + 1;
  meta.textContent = data.total === 0
    ? `No results (${data.took_ms.toFixed(2)} ms)`
    : `${from}–${from + data.hits.length - 1} of ${data.total.toLocaleString()} results ` +
      `(${data.took_ms.toFixed(2)} ms${data.cached ? ", cached" : ""})`;

  const dym = $("dym");
  dym.hidden = !data.did_you_mean;
  if (data.did_you_mean) $("dym-link").textContent = data.did_you_mean;

  const results = $("results");
  results.replaceChildren();
  if (data.total === 0) {
    results.append(el("li", { className: "empty", textContent: "Try different or fewer words." }));
  }
  for (const hit of data.hits) {
    const isWeb = /^https?:\/\//i.test(hit.url);
    const title = isWeb
      ? el("a", { className: "title", href: hit.url, textContent: hit.title, rel: "noopener", target: "_blank" })
      : el("span", { className: "title", textContent: hit.title });
    const snippet = el("p", { className: "snippet" });
    for (const frag of hit.snippet || []) {
      snippet.append(frag.hl ? el("mark", { textContent: frag.text }) : frag.text);
    }
    // For local files the title is often just the path, so don't repeat it.
    const parts = hit.title === hit.url ? [title, snippet] : [el("div", { className: "url", textContent: hit.url }), title, snippet];
    results.append(el("li", {}, parts));
  }

  const pages = Math.ceil(data.total / data.page_size);
  $("pager").hidden = pages <= 1;
  $("prev").disabled = data.page <= 1;
  $("next").disabled = data.page >= Math.min(pages, 100);
  $("page-info").textContent = `Page ${data.page} of ${pages.toLocaleString()}`;
  window.scrollTo({ top: 0 });
}

function renderError(msg) {
  $("intro").hidden = true;
  $("results").replaceChildren(el("li", { className: "empty", textContent: `Error: ${msg}` }));
  $("pager").hidden = true;
}

// ---------- autocomplete ----------

async function updateSuggestions() {
  const q = input.value;
  const seq = ++suggestSeq;
  if (!q.trim() || q.endsWith(" ")) return hideSuggestions();
  try {
    const data = await getJSON(`/api/suggest?q=${encodeURIComponent(q)}&n=8`);
    if (seq !== suggestSeq) return; // a newer keystroke already won
    showSuggestions(q, data.suggestions);
  } catch {
    hideSuggestions();
  }
}

function showSuggestions(typed, items) {
  list.replaceChildren();
  active = -1;
  if (!items.length) return hideSuggestions();
  const lower = typed.toLowerCase();
  items.forEach((s, i) => {
    // Typed part in normal weight, completion in bold (like most engines).
    const li = el("li", { role: "option", id: `sug-${i}` }, s.startsWith(lower)
      ? [el("b", { textContent: s.slice(0, lower.length) }), el("span", { textContent: s.slice(lower.length) })]
      : [s]);
    li.addEventListener("mousedown", (e) => { e.preventDefault(); search(s); });
    list.append(li);
  });
  list.hidden = false;
  input.setAttribute("aria-expanded", "true");
}

function hideSuggestions() {
  list.hidden = true;
  active = -1;
  input.setAttribute("aria-expanded", "false");
}

function moveActive(delta) {
  const items = [...list.children];
  if (list.hidden || !items.length) return;
  active = (active + delta + items.length) % items.length;
  items.forEach((li, i) => li.setAttribute("aria-selected", String(i === active)));
  input.value = items[active].textContent;
}

// ---------- wiring ----------

$("search-form").addEventListener("submit", (e) => { e.preventDefault(); search(input.value); });
input.addEventListener("input", () => {
  clearTimeout(suggestTimer);
  suggestTimer = setTimeout(updateSuggestions, 120); // debounce keystrokes
});
input.addEventListener("keydown", (e) => {
  if (e.key === "ArrowDown") { e.preventDefault(); moveActive(1); }
  else if (e.key === "ArrowUp") { e.preventDefault(); moveActive(-1); }
  else if (e.key === "Escape") hideSuggestions();
});
input.addEventListener("blur", () => setTimeout(hideSuggestions, 100));
document.addEventListener("keydown", (e) => {
  if (e.key === "/" && document.activeElement !== input) { e.preventDefault(); input.focus(); }
});
$("dym-link").addEventListener("click", (e) => { e.preventDefault(); search(e.target.textContent); });
$("prev").addEventListener("click", () => search(state.q, state.page - 1));
$("next").addEventListener("click", () => search(state.q, state.page + 1));
window.addEventListener("popstate", (e) => {
  if (e.state && e.state.q) search(e.state.q, e.state.page, false);
});

(async function init() {
  const params = new URLSearchParams(location.search);
  if (params.get("q")) search(params.get("q"), Number(params.get("page")) || 1, false);
  try {
    const s = (await getJSON("/api/stats")).index;
    $("footer").textContent =
      `${s.documents.toLocaleString()} documents · ${s.terms.toLocaleString()} terms · ` +
      `${s.postings.toLocaleString()} postings`;
  } catch { /* stats are optional */ }
})();
