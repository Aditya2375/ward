/* Ward, the page is built from a recorded run. Nothing here is invented. */
(function () {
  "use strict";
  var W = window.WARD;
  if (!W) return;

  var $ = function (id) { return document.getElementById(id); };
  var fmt = function (us) { return us >= 1000 ? (us / 1000).toFixed(2) + " ms" : us + " µs"; };
  var esc = function (s) {
    return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
  };

  $("version").textContent = W.version;
  $("footKernel").textContent = "linux " + W.kernel + " · " + W.arch;
  $("footDate").textContent = W.captured.date;
  $("traceKernel").textContent = "kernel " + W.kernel + " · " + W.arch;
  $("stepCount").textContent = String(W.counts.steps);

  /* ---- hero stats ---- */
  var stats = [
    [W.timing.wall_ms.median.toFixed(2), "ms", "median wall time"],
    [String(W.counts.steps), "", "recorded steps"],
    [String(W.counts.namespaces), "", "namespaces"],
    ["0", "", "capabilities left"]
  ];
  $("stats").innerHTML = stats.map(function (s) {
    return "<div><dt>" + s[2] + "</dt><dd>" + s[0] + "<span>" + s[1] + "</span></dd></div>";
  }).join("");

  /* ---- terminal ---- */
  $("terminal").innerHTML = W.demo.lines.map(function (line, i) {
    if (i === 0) return "<span>" + esc(line) + "</span>";
    var at = line.indexOf(": ");
    if (at < 0) return esc(line);
    return '<span class="k">' + esc(line.slice(0, at + 1)) + '</span> <span class="v">' + esc(line.slice(at + 2)) + "</span>";
  }).join("\n");

  /* ---- step player ---- */
  var steps = W.runs.basic;
  var maxUs = Math.max.apply(null, steps.map(function (s) { return s.us; }));
  var current = 0;

  $("runbar").innerHTML = steps.map(function (s, i) {
    var h = Math.round(8 + 38 * Math.sqrt(s.us / maxUs));
    return '<button type="button" data-i="' + i + '" aria-selected="' + (i === 0) + '"' +
      ' class="' + (s.ok ? "" : "is-failed") + '" style="height:' + h + 'px"' +
      ' aria-label="' + esc(s.name + ", " + fmt(s.us)) + '"' +
      ' title="' + esc(s.name + " · " + fmt(s.us)) + '"></button>';
  }).join("");

  $("steps").innerHTML = steps.map(function (s, i) {
    return '<li><button type="button" data-i="' + i + '" aria-selected="' + (i === 0) + '"' +
      ' class="' + (s.ok ? "" : "failed") + '">' +
      '<span class="i">' + String(i + 1).padStart(2, "0") + "</span>" +
      '<span class="n">' + esc(s.name) + '<span class="phase">' + esc(s.phase) + "</span></span>" +
      '<span class="t">' + fmt(s.us) + "</span></button></li>";
  }).join("");

  function codeHTML(snippet) {
    var lines = snippet.code.split("\n");
    var start = snippet.first;
    return lines.map(function (line, i) {
      var cls = (start + i) === snippet.line ? ' class="hl"' : "";
      return "<span" + cls + '><span class="ln">' + (start + i) + "</span>" + esc(line) + "</span>";
    }).join("\n");
  }

  function render(i) {
    current = i;
    var s = steps[i];
    Array.prototype.forEach.call(document.querySelectorAll("[data-i]"), function (el) {
      el.setAttribute("aria-selected", String(Number(el.dataset.i) === i));
    });
    $("detailTitle").textContent = s.name;
    $("detailTime").textContent = fmt(s.us) + " · " + s.phase + (s.ok ? "" : " · failed");
    $("detailWhat").textContent = s.what || "";
    if (s.snippet) {
      $("detailCode").classList.remove("is-empty");
      $("codeFile").textContent = s.snippet.file;
      $("codeLine").textContent = "line " + s.snippet.line;
      $("codeBody").innerHTML = codeHTML(s.snippet);
    } else {
      $("detailCode").classList.add("is-empty");
      $("codeFile").textContent = "";
      $("codeLine").textContent = "";
      $("codeBody").innerHTML = "";
    }
    var obs = "recorded: " + s.detail;
    if (s.note) obs += " · " + s.note;
    $("detailObs").innerHTML = "<b>trace</b> " + esc(obs);
  }

  document.addEventListener("click", function (e) {
    var el = e.target.closest("[data-i]");
    if (el) render(Number(el.dataset.i));
  });
  document.addEventListener("keydown", function (e) {
    if (e.key === "ArrowRight") { render(Math.min(steps.length - 1, current + 1)); }
    if (e.key === "ArrowLeft") { render(Math.max(0, current - 1)); }
  });
  render(0);

  /* ---- host vs container ---- */
  var f = W.demo.facts;
  var waitStep = W.runs.basic.filter(function (s) { return s.name === "wait for container"; })[0];
  var hostIfaces = W.net.host.join(", ");
  var sameNet = W.net.host.join(",") === W.net.container.join(",");
  var rows = [
    ["process id", "pid " + (waitStep ? waitStep.detail.replace("pid ", "") : "?") + " (the ward process)", "pid " + f.pid + " (top of its own tree)"],
    ["hostname", W.captured.host, f.hostname],
    ["uid", W.captured.hostuid, f.uid + " (mapped from the host user)"],
    ["capabilities", "whatever the shell had", "CapEff " + f.cap_effective],
    ["/tmp", "the host's /tmp", f.tmp_private === "true" ? "a private tmpfs (statfs magic 0x01021994)" : "not private"],
    ["/proc", "the host's procfs", f.proc_mounted === "true" ? "its own procfs" : "not mounted: the host refused mount(2)"],
    ["network", hostIfaces, sameNet ? "the same " + W.net.container.length + " interfaces: no network namespace" : "its own interfaces"],
    ["namespaces", "the host's", "user · pid · uts · mount · ipc"]
  ];
  $("compare").querySelector("tbody").innerHTML = rows.map(function (r) {
    return "<tr><td>" + esc(r[0]) + "</td><td>" + esc(r[1]) + "</td><td>" + esc(r[2]) + "</td></tr>";
  }).join("");

  /* ---- cgroup calculator ---- */
  var maxEl = $("memMax"), useEl = $("memUse");
  function calc() {
    var max = Number(maxEl.value), use = Number(useEl.value);
    $("memMaxOut").textContent = max + " MB";
    $("memUseOut").textContent = use + " MB";
    var ratio = use / max;
    var out;
    if (use > max) {
      out = '<span class="bad">Killed.</span> The payload asks for more than memory.max, the kernel reclaims what it can, then the OOM killer takes the largest process in the cgroup.';
    } else if (ratio > 0.85) {
      out = "Runs, at " + Math.round(ratio * 100) + "% of the limit. One allocation spike and the OOM killer is back.";
    } else {
      out = "Runs with " + (max - use) + " MB of headroom. Page cache counts against the limit and is reclaimed first.";
    }
    $("calcVerdict").innerHTML = out;
  }
  maxEl.addEventListener("input", calc);
  useEl.addEventListener("input", calc);
  calc();

  /* ---- the limits run: what was asked for, and what happened ---- */
  var limits = W.limits || { requested: {}, applied: false };
  var asked = Object.keys(limits.requested || {}).sort().map(function (k) {
    var v = limits.requested[k];
    if (k === "memory.max" && /^[0-9]+$/.test(v)) {
      v = (v / 1048576).toFixed(0) + " MB (" + v + " bytes)";
    }
    return k + "=" + v;
  }).join(", ");
  var limitStep = W.runs.limits.filter(function (s) { return s.name === "cgroup create"; })[0];
  var wrote = W.runs.limits.filter(function (s) { return s.name === "memory.max"; })[0];

  $("refuseIntro").textContent = limits.applied
    ? "On this host the cgroup directory was writable, so every limit below took effect before the payload was released."
    : "On this host the cgroup directory is not delegated, so the write fails. Ward records the refusal, marks the step failed, and still runs the payload, because the alternative is a container that will not start on a machine where the limit is optional.";
  $("refuseExit").textContent = limits.applied
    ? "Requested " + asked + "; applied: yes. The payload ran with those limits in force."
    : "Requested " + asked + "; applied: no. The run exited 125, not 0, so a script cannot mistake it for a limited run.";

  var excerptStep = limitStep || wrote;
  if (excerptStep && excerptStep.snippet) {
    $("refuseBody").innerHTML = codeHTML(excerptStep.snippet);
    $("refuseFile").textContent = excerptStep.snippet.file + " · line " + excerptStep.snippet.line;
  }
  if (limitStep) {
    $("refuseTrace").innerHTML = "<b>trace</b> " + esc(limitStep.name + " → " + (limitStep.ok ? "ok" : "failed") + ": " + limitStep.detail + (limitStep.note ? " · " + limitStep.note : ""));
  }

  /* ---- what it is not ---- */
  var nots = [
    ["Not a Docker replacement", "No images, no registry, no layers, no overlayfs. You hand ward a directory; it becomes the container's root."],
    ["The host's network, unless you ask", "Ward creates no network namespace by default, so the payload joins the host's stack and can reach anything the host can, loopback services included. Pass --net for an empty namespace with loopback down and no DNS. There is no CNI, no veth pair, no port mapping."],
    ["No syscall filter", "Capabilities are not seccomp. Ward does not install a seccomp profile or an LSM policy, so the syscall surface is the kernel's full one."],
    ["One uid, not a range", "The container's root is mapped to the single host uid that started it. Subuid ranges, and therefore rootless multi-user containers, are out of scope."],
    ["The payload is PID 1, with the rules that follow", "An unhandled signal sent from inside the container does not kill it, and nothing reaps its orphans: a payload that forks has to wait on its own children. ward --timeout kills the container from the host, where PID 1 is killable."],
    ["Limits need delegation", "cgroup v2 writes require a delegated subtree. When the host refuses, ward records the refusal, exits 125 and names the failed write in the trace."],
    ["No security claim", "This is a study of the mechanism, built to be read. Use a hardened runtime for anything that matters."]
  ];
  $("nots").innerHTML = nots.map(function (n, i) {
    return '<li><span class="n">' + String(i + 1).padStart(2, "0") + "</span><div><h3>" + esc(n[0]) + "</h3><p>" + esc(n[1]) + "</p></div></li>";
  }).join("");

  /* ---- the trace itself ---- */
  if ($("traceBody")) $("traceBody").textContent = W.traceExcerpt;

  /* ---- reveal ---- */
  var targets = document.querySelectorAll(".chapter, .hero__text, .terminal, .compare, .split, .nots, .code--wide, .trace");
  if ("IntersectionObserver" in window) {
    var io = new IntersectionObserver(function (entries) {
      entries.forEach(function (entry) {
        if (entry.isIntersecting) { entry.target.classList.add("in"); io.unobserve(entry.target); }
      });
    }, { rootMargin: "0px 0px -8% 0px", threshold: 0.06 });
    Array.prototype.forEach.call(targets, function (t) { t.classList.add("reveal"); io.observe(t); });
  }
})();
