"use strict";

// Scheduler policy and results are server-owned; local preferences never enable it.
let automaticAudio = null;
let automaticSaving = false;
async function loadAutomaticAudio() {
  automaticAudio = await api(BASE + "/automatic-audio");
  renderAutomaticAudio();
}
function automaticTime(value) {
  return value && !value.startsWith("0001-") ? new Date(value).toLocaleString() : "—";
}
function renderAutomaticAudio() {
  if (!automaticAudio) return;
  const state = automaticAudio;
  $("automatic-enabled").checked = state.enabled;
  $("automatic-enabled").disabled = automaticSaving;
  $("automatic-status").textContent = state.running ? "正在检查" : state.enabled ? "已启用" : "已关闭";
  $("automatic-next").textContent = automaticTime(state.next_run);
  $("automatic-last").textContent = automaticTime(state.last_run);
  $("automatic-candidates").textContent = state.candidates || 0;
  $("automatic-error").textContent = state.last_error || "";
  $("automatic-error").hidden = !state.last_error;
  const labels = {passed:"通过", disabled:"未通过，已停用", inconclusive:"请求异常，未停用", error:"操作失败，未停用", skipped:"已跳过", unchanged:"未更改"};
  // Escape account metadata using the existing renderer's text helper.
  $("automatic-rows").innerHTML = [...(state.entries || [])].reverse().map(entry =>
    `<tr><td>${esc(automaticTime(entry.at))}</td><td>${esc(entry.name || entry.account_id)} <span class="mono">#${esc(entry.account_id)}</span></td><td>${esc(labels[entry.action] || entry.action)}</td><td class="mono">${Number(entry.result?.input_tokens || 0)} / ${Number(entry.result?.output_tokens || 0)}</td><td>${esc(entry.error || entry.result?.error || entry.result?.answer || "—")}</td></tr>`
  ).join("") || '<tr><td colspan="5" class="empty">暂无自动检查记录</td></tr>';
}
function initializeAutomaticAudio() {
  $("automatic-enabled").addEventListener("change", async event => {
    if (automaticSaving) return;
    const enabled = event.target.checked;
    automaticSaving = true;
    renderAutomaticAudio();
    try {
      automaticAudio = await api(BASE + "/automatic-audio", {method:"POST",body:{enabled}});
    } catch (error) {
      setNotice("flash", "自动检查设置保存失败：" + error.message);
    } finally {
      automaticSaving = false;
      renderAutomaticAudio();
    }
  });
}
