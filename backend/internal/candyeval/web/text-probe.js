"use strict";

// Ciallo and audio share the existing text-result controls, rows and history.
function createTextProbe(test, field, labels, countFailures = false) {
  const expanded = new Set(), answersExpanded = new Set(), selected = new Set();
  const control = name => $(test + "-" + name);
  const runs = () => boundedInput(test + "-runs", 1, 10);
  const scopeMatch = r => r.model === control("model").value && (r.effort || "none") === control("effort").value;
  const statuses = {correct: ["ok", labels[0]], wrong: ["bad", labels[1]], failed: ["err", "请求失败"], skipped: ["skip", "已跳过"]};
  const kind = r => (statuses[r.status] || statuses.failed)[0];
  const verdict = r => statusPill(kind(r), (statuses[r.status] || statuses.failed)[1]);
  const recordMeta = r => `<div class="result-meta">${verdict(r)}${metric("calendar", "测试时间", fmtTime(r.time))}${modelMeta(r)}</div>`;

  function history(a, r) {
    // Expansion is keyed by both account and record, so polling preserves it.
    const key = answerKey(a.id, r), open = answersExpanded.has(key);
    const bodyID = `${test}-answer-${encodeURIComponent(a.id)}-${encodeURIComponent(r.id)}`;
    return historyCard(r, `<div class="answer ${open ? "expanded" : ""}">${verdict(r)}
      <button class="answer-toggle" type="button" data-answer="${esc(key)}" aria-expanded="${open}" aria-controls="${esc(bodyID)}" aria-label="${open ? "收起文本" : "展开文本"}">${answerToggle(open)}</button>
      <div id="${esc(bodyID)}" class="answer-content ${r.error ? "error" : "markdown"}">${answerHTML(r)}</div></div>`);
  }

  function renderRow(a) {
    const records = a[field], last = records.at(-1);
    // Audio transport errors count against capability; Ciallo keeps its scope.
    const graded = records.filter(r => scopeMatch(r) && (r.status === "correct" || r.status === "wrong" || (countFailures && r.status === "failed")));
    const correct = graded.filter(r => r.status === "correct").length;
    const rate = graded.length ? `<b class="mono">${Math.round(correct / graded.length * 100)}%</b><small class="mono">${correct}/${graded.length}</small>` : '<span class="none">—</span>';
    const marks = records.map(r => `<button class="mark-hit" type="button" data-text-test="${test}" data-credential="${esc(a.id)}" data-record="${esc(r.id)}" aria-label="${esc(fmtTime(r.time) + " " + modelName(r) + " " + (statuses[r.status]?.[1] || ""))}">${icon(STATUS_ICONS[kind(r)], `mark ${kind(r)} ${scopeMatch(r) ? "" : "dim"}`)}</button>`).join("");
    const progress = a.running?.test === test && `${a.running.done}/${a.running.total}`;
    const blocker = runBlocker(test, a);
    const button = progress
      ? `<button class="btn ghost" type="button" aria-label="测试中 ${progress}" data-tip disabled>${icon("loader-circle", "spin")}<span class="mono">${progress}</span></button>`
      : `<button class="btn" type="button" data-text-probe-run="${esc(a.id)}" ${disabledFor(blocker)}>${icon("play")}测试</button>`;
    return credentialRow({
      test, credential: a, selected: selected.has(a.id), open: expanded.has(a.id), selectable: !blocker, button,
      result: latestResult(last, verdict), meta: `<div class="rate">${rate}</div><div class="marks">${marks}</div>`, tested: records.length > 0,
      history: () => [...records].reverse().map(r => history(a, r)).join(""),
    });
  }

  function run(body) {
    // The shared dispatcher adds the selected-account model catalog once.
    if (!control("toolbar").reportValidity()) return;
    return startTest(test, {...body, model: control("model").value, effort: control("effort").value, runs: runs()});
  }
  function tip(target) {
    // Resolve against fresh state rather than holding a stale record object.
    const r = credentials.find(a => a.id === target.dataset.credential)?.[field].find(r => r.id === target.dataset.record);
    return r ? `${recordMeta(r)}<div class="metrics">${r.status === "skipped" ? "" : metrics(r)}</div><div class="tip-text ${r.error ? "error" : "markdown"}">${answerHTML(r)}</div>` : "";
  }
  function render() {
    control("rate-scope").textContent = `${labels[2]}按 ${modelName({model: control("model").value, effort: control("effort").value})} 统计`;
    renderSelection(test, selected, "测试");
    control("clear").disabled = pending || credentials.every(a => !a[field].length);
    renderList(test, renderRow);
  }
  function initialize() {
    // Keep the original controls and event delegation for both result tables.
    fillSelect(test + "-effort", DEFAULT_EFFORTS, preference(test + "-effort", DEFAULT_EFFORT), DEFAULT_EFFORT);
    control("runs").value = preference(test + "-runs", 1);
    control("runs").value = runs();
    for (const name of ["model", "effort"]) control(name).addEventListener("change", render);
    control("runs").addEventListener("change", () => { control("runs").value = runs(); });
    control("rows").addEventListener("click", e => {
      if (e.target.closest("label")) return;
      const hit = e.target.closest("[data-record]");
      if (hit) return showTip(hit);
      const toggle = e.target.closest("[data-answer]");
      if (toggle) {
        const key = toggle.dataset.answer, open = !answersExpanded.has(key);
        open ? answersExpanded.add(key) : answersExpanded.delete(key);
        toggle.closest(".answer").classList.toggle("expanded", open);
        toggle.setAttribute("aria-expanded", open);
        toggle.setAttribute("aria-label", open ? "收起文本" : "展开文本");
        toggle.innerHTML = answerToggle(open);
        return;
      }
      const btn = e.target.closest("[data-text-probe-run]");
      if (btn) return run({credential_ids: [btn.dataset.textProbeRun]});
      const row = e.target.closest("[data-row]");
      if (!row) return;
      expanded.has(row.dataset.row) ? expanded.delete(row.dataset.row) : expanded.add(row.dataset.row);
      render();
    });
  }
  return {expanded, answersExpanded, selected, run, tip, render, initialize, renderRow, scopeMatch};
}
