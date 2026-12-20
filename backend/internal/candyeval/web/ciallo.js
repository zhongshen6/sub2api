"use strict";

const cialloExpanded = new Set();
const cialloAnswersExpanded = new Set();
const cialloSelected = new Set();

const cialloRuns = () => boundedInput("ciallo-runs", 1, 10);

const cialloScopeMatch = (r) => r.model === $("ciallo-model").value && (r.effort || "none") === $("ciallo-effort").value;
const CIALLO_STATUS = { correct: ["ok", "命中"], wrong: ["bad", "未命中"], failed: ["err", "请求失败"], skipped: ["skip", "已跳过"] };
const cialloKind = (r) => (CIALLO_STATUS[r.status] || CIALLO_STATUS.failed)[0];
const cialloVerdict = (r) => statusPill(cialloKind(r), (CIALLO_STATUS[r.status] || CIALLO_STATUS.failed)[1]);
const cialloRecordMeta = (r) => `<div class="result-meta">${cialloVerdict(r)}${metric("calendar", "测试时间", fmtTime(r.time))}${modelMeta(r)}</div>`;

function cialloHistory(a, r) {
  const key = answerKey(a.id, r);
  const answerOpen = cialloAnswersExpanded.has(key);
  const bodyID = `ciallo-answer-${encodeURIComponent(a.id)}-${encodeURIComponent(r.id)}`;
  return historyCard(r, `<div class="answer ${answerOpen ? "expanded" : ""}">${cialloVerdict(r)}
    <button class="answer-toggle" type="button" data-answer="${esc(key)}" aria-expanded="${answerOpen}" aria-controls="${esc(bodyID)}" aria-label="${answerOpen ? "收起文本" : "展开文本"}">${answerToggle(answerOpen)}</button>
    <div id="${esc(bodyID)}" class="answer-content ${r.error ? "error" : "markdown"}">${answerHTML(r)}</div>
  </div>`);
}

function renderCialloRow(a) {
  const records = a.ciallos, last = records.at(-1);
  const graded = records.filter((r) => cialloScopeMatch(r) && (r.status === "correct" || r.status === "wrong"));
  const correct = graded.filter((r) => r.status === "correct").length;

  const rate = graded.length
    ? `<b class="mono">${Math.round((correct / graded.length) * 100)}%</b><small class="mono">${correct}/${graded.length}</small>`
    : `<span class="none">—</span>`;
  const marks = records.map((r) => `<button class="mark-hit" type="button" data-text-test="ciallo" data-credential="${esc(a.id)}" data-record="${esc(r.id)}" aria-label="${esc(`${fmtTime(r.time)} ${modelName(r)} ${CIALLO_STATUS[r.status]?.[1] || ""}`)}">${icon(STATUS_ICONS[cialloKind(r)], `mark ${cialloKind(r)} ${cialloScopeMatch(r) ? "" : "dim"}`)}</button>`).join("");
  const progress = a.running?.test === "ciallo" && `${a.running.done}/${a.running.total}`;
  const blocker = runBlocker("ciallo", a);
  const button = progress
    ? `<button class="btn ghost" type="button" aria-label="测试中 ${progress}" data-tip disabled>${icon("loader-circle", "spin")}<span class="mono">${progress}</span></button>`
    : `<button class="btn" type="button" data-ciallo-run="${esc(a.id)}" ${disabledFor(blocker)}>${icon("play")}测试</button>`;

  return credentialRow({
    test: "ciallo", credential: a, selected: cialloSelected.has(a.id), open: cialloExpanded.has(a.id), selectable: !blocker, button,
    result: latestResult(last, cialloVerdict), meta: `<div class="rate">${rate}</div><div class="marks">${marks}</div>`, tested: records.length > 0,
    history: () => [...records].reverse().map((r) => cialloHistory(a, r)).join(""),
  });
}

function runCiallo(body) {
  if (!$("ciallo-toolbar").reportValidity()) return;
  return startTest("ciallo", { ...body, model: $("ciallo-model").value, effort: $("ciallo-effort").value, runs: cialloRuns() });
}

function cialloTip(target) {
  const r = credentials.find((a) => a.id === target.dataset.credential)?.ciallos.find((r) => r.id === target.dataset.record);
  return r ? `${cialloRecordMeta(r)}
    <div class="metrics">${r.status === "skipped" ? "" : metrics(r)}</div>
    <div class="tip-text ${r.error ? "error" : "markdown"}">${answerHTML(r)}</div>` : "";
}

function renderCiallo() {
  $("ciallo-rate-scope").textContent = `命中率按 ${modelName({ model: $("ciallo-model").value, effort: $("ciallo-effort").value })} 统计`;
  renderSelection("ciallo", cialloSelected, "测试");
  $("ciallo-clear").disabled = pending || credentials.every((a) => !a.ciallos.length);
  renderList("ciallo", renderCialloRow);
}

function initializeCiallo() {
  fillSelect("ciallo-effort", DEFAULT_EFFORTS, preference("ciallo-effort", DEFAULT_EFFORT), DEFAULT_EFFORT);
  $("ciallo-runs").value = preference("ciallo-runs", 1);
  $("ciallo-runs").value = cialloRuns();

  for (const id of ["ciallo-model", "ciallo-effort"]) $(id).addEventListener("change", render);
  $("ciallo-runs").addEventListener("change", () => { $("ciallo-runs").value = cialloRuns(); });
  $("ciallo-rows").addEventListener("click", (e) => {
    if (e.target.closest("label")) return;
    const hit = e.target.closest("[data-record]");
    if (hit) return showTip(hit);
    const toggle = e.target.closest("[data-answer]");
    if (toggle) {
      const key = toggle.dataset.answer;
      const open = !cialloAnswersExpanded.has(key);
      open ? cialloAnswersExpanded.add(key) : cialloAnswersExpanded.delete(key);
      toggle.closest(".answer").classList.toggle("expanded", open);
      toggle.setAttribute("aria-expanded", open);
      toggle.setAttribute("aria-label", open ? "收起文本" : "展开文本");
      toggle.innerHTML = answerToggle(open);
      return;
    }
    const btn = e.target.closest("[data-ciallo-run]");
    if (btn) return runCiallo({ credential_ids: [btn.dataset.cialloRun] });
    const row = e.target.closest("[data-row]");
    if (!row) return;
    const id = row.dataset.row;
    cialloExpanded.has(id) ? cialloExpanded.delete(id) : cialloExpanded.add(id);
    render();
  });
}
