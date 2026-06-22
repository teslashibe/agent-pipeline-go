const state = {
  refreshMs: 10000,
  timer: null
};

const byId = (id) => document.getElementById(id);
const text = (value, fallback = "-") => {
  if (value === null || value === undefined || value === "") return fallback;
  return String(value);
};

function fmtTime(value) {
  if (!value || value.startsWith("0001-")) return "-";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "-";
  return date.toLocaleString();
}

function setText(id, value) {
  byId(id).textContent = value;
}

function badge(status) {
  const clean = text(status, "unknown").toLowerCase();
  const span = document.createElement("span");
  span.className = `badge status-${clean}`;
  span.textContent = clean;
  return span;
}

function link(url, label) {
  if (!url) return document.createTextNode(text(label));
  const a = document.createElement("a");
  a.href = url;
  a.textContent = text(label);
  a.target = "_blank";
  a.rel = "noreferrer";
  return a;
}

function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}

function issueURL(repo, issue) {
  if (!repo || !issue) return "";
  return `https://github.com/${repo}/issues/${issue}`;
}

function renderPipelines(rows, repo) {
  const tbody = byId("pipelines");
  clear(tbody);
  if (!rows.length) {
    const tr = document.createElement("tr");
    const td = document.createElement("td");
    td.colSpan = 11;
    td.className = "empty";
    td.textContent = "No pipeline state files found.";
    tr.appendChild(td);
    tbody.appendChild(tr);
    return;
  }
  for (const row of rows) {
    const tr = document.createElement("tr");
    if (row.historical) tr.className = "historical-row";
    const source = row.state_root || row.state_source || row.state_file || "-";
    const detail = row.recovery_summary || row.handoff_summary || row.review_output_summary || row.error_summary || row.blocking_issues?.join("; ") || "-";
    const cells = [
      badge(row.display_status),
      row.latest_for_issue ? "latest" : "historical",
      text(row.stage),
      row.issue ? link(issueURL(repo, row.issue), `#${row.issue}`) : document.createTextNode("-"),
      text(row.branch),
      row.pr_number ? link(row.pr_url, `#${row.pr_number}`) : document.createTextNode("-"),
      `${text(row.worker_status)}${row.worker_pid ? ` (${row.worker_pid})` : ""}`,
      fmtTime(row.updated_at),
      source,
      row.qa_runtime_status ? badge(row.qa_runtime_status) : document.createTextNode("-"),
      detail
    ];
    cells.forEach((cell, index) => {
      const td = document.createElement("td");
      if (index === 9 && cell !== "-") td.className = "error-text";
      if (cell instanceof Node) td.appendChild(cell);
      else td.textContent = cell;
      tr.appendChild(td);
    });
    tbody.appendChild(tr);
  }
}

function renderIssueList(id, items) {
  const root = byId(id);
  clear(root);
  if (!items.length) {
    const empty = document.createElement("div");
    empty.className = "empty";
    empty.textContent = "No queued issues found.";
    root.appendChild(empty);
    return;
  }
  for (const item of items) {
    const el = document.createElement("div");
    el.className = "item";
    const body = document.createElement("div");
    const title = document.createElement("div");
    title.className = "item-title";
    title.appendChild(link(item.url, `#${item.number} ${item.title}`));
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = `${text(item.author)} · ${fmtTime(item.updated_at)} · ${item.labels?.join(", ") || "no labels"}`;
    body.append(title, meta);
    el.append(body, badge(item.status));
    root.appendChild(el);
  }
}

function renderPRList(id, items) {
  const root = byId(id);
  clear(root);
  if (!items.length) {
    const empty = document.createElement("div");
    empty.className = "empty";
    empty.textContent = "No recent PRs found.";
    root.appendChild(empty);
    return;
  }
  for (const item of items) {
    const el = document.createElement("div");
    el.className = "item";
    const body = document.createElement("div");
    const title = document.createElement("div");
    title.className = "item-title";
    title.appendChild(link(item.url, `#${item.number} ${item.title}`));
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = `${text(item.author)} · ${text(item.head_ref)} -> ${text(item.base_ref)} · ${fmtTime(item.updated_at)}`;
    body.append(title, meta);
    el.append(body, badge(item.status));
    root.appendChild(el);
  }
}

function renderBlockers(items) {
  const root = byId("blockers");
  clear(root);
  if (!items.length) {
    const empty = document.createElement("div");
    empty.className = "empty";
    empty.textContent = "No failed or blocked pipeline state found.";
    root.appendChild(empty);
    return;
  }
  for (const item of items) {
    const el = document.createElement("div");
    el.className = "item";
    const body = document.createElement("div");
    const title = document.createElement("div");
    title.className = "item-title";
    title.textContent = `${item.pipeline || item.source} ${item.stage ? `at ${item.stage}` : ""}`;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = `${item.summary} · ${item.state_file || "no state file"} · ${fmtTime(item.updated_at)}`;
    body.append(title, meta);
    el.append(body, badge("blocked"));
    root.appendChild(el);
  }
}

function renderErrors(items) {
  const panel = byId("github-errors");
  const root = byId("github-error-list");
  clear(root);
  panel.hidden = !items.length;
  for (const item of items) {
    const el = document.createElement("div");
    el.className = "item";
    const body = document.createElement("div");
    const title = document.createElement("div");
    title.className = "item-title";
    title.textContent = item.source;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = item.summary;
    body.append(title, meta);
    el.append(body, badge("failed"));
    root.appendChild(el);
  }
}

function renderSupervisor(supervisor) {
  const root = byId("supervisor-decisions");
  const qaRoot = byId("qa-runtime-gates");
  clear(root);
  clear(qaRoot);
  const decisions = supervisor?.decisions || [];
  if (!decisions.length) {
    const empty = document.createElement("div");
    empty.className = "empty";
    empty.textContent = "No supervisor actions needed.";
    root.appendChild(empty);
    return;
  }
  for (const item of decisions) {
    const el = document.createElement("div");
    el.className = "item";
    const body = document.createElement("div");
    const title = document.createElement("div");
    title.className = "item-title";
    title.textContent = `${text(item.action)} ${item.issue ? `#${item.issue}` : item.pr_number ? `PR #${item.pr_number}` : ""}`;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    meta.textContent = `${text(item.type)} · ${text(item.repo)} · ${text(item.reason)}`;
    body.append(title, meta);
    el.append(body, badge(item.severity || "queued"));
    root.appendChild(el);
  }
  const gates = supervisor?.qa_runtime_gates || [];
  if (!gates.length) return;
  for (const gate of gates) {
    const el = document.createElement("div");
    el.className = "item";
    const body = document.createElement("div");
    const title = document.createElement("div");
    title.className = "item-title";
    title.textContent = `${gate.pipeline_id || "pipeline"} ${gate.pr_number ? `PR #${gate.pr_number}` : gate.issue ? `#${gate.issue}` : ""}`;
    const meta = document.createElement("div");
    meta.className = "item-meta";
    const reasons = gate.summary?.blocking_reasons?.join("; ") || gate.summary?.recommended_next_action || "no QA/runtime blockers";
    meta.textContent = `QA/runtime · ${text(gate.repo)} · ${reasons}`;
    body.append(title, meta);
    el.append(body, badge(gate.summary?.status || "unknown"));
    qaRoot.appendChild(el);
  }
}

function render(data) {
  state.refreshMs = Math.max(2000, (data.refresh_seconds || 10) * 1000);
  setText("repo", `Repo: ${text(data.repo)}`);
  setText("updated", `Updated: ${fmtTime(data.generated_at)}`);
  setText("running-count", data.running_count || 0);
  setText("pipeline-count", data.pipelines?.length || 0);
  setText("queue-count", data.queued_issues?.length || 0);
  setText("pr-count", data.recent_prs?.length || 0);
  setText("supervisor-count", data.supervisor?.decision_count || 0);
  setText("supervisor-owner", data.supervisor?.owner ? `Owner: ${data.supervisor.owner}` : "");
  setText("state-dir", data.state_dirs?.length ? data.state_dirs.join(", ") : data.state_dir || "");
  setText("queue-labels", data.queue_labels?.join(", ") || "");
  renderSupervisor(data.supervisor || {});
  renderPipelines(data.pipelines || [], data.repo || "");
  renderIssueList("queued-issues", data.queued_issues || []);
  renderPRList("recent-prs", data.recent_prs || []);
  renderBlockers(data.blockers || []);
  renderErrors(data.github_errors || []);
}

async function refresh() {
  try {
    const response = await fetch("/api/dashboard", { cache: "no-store" });
    if (!response.ok) throw new Error(`dashboard API returned ${response.status}`);
    render(await response.json());
  } catch (error) {
    setText("updated", `Refresh failed: ${error.message}`);
  } finally {
    clearTimeout(state.timer);
    state.timer = setTimeout(refresh, state.refreshMs);
  }
}

refresh();
