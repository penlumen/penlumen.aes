// The exam screen: one question at a time, answers saved as they change
// (written answers as the student types), a countdown, check-ins for the
// live monitor, and a check before submitting. Without this script the page
// still works: every question shows, and Submit sends all the answers.
(function () {
  "use strict";

  var root = document.querySelector("[data-exam]");
  if (!root) return;

  var attempt = root.dataset.attempt;
  var form = root.querySelector("[data-exam-form]");
  var sections = Array.prototype.slice.call(root.querySelectorAll("[data-question]"));
  var navLinks = Array.prototype.slice.call(root.querySelectorAll("[data-goto]"));
  var segments = Array.prototype.slice.call(root.querySelectorAll("[data-seg]"));
  var saveState = root.querySelector("[data-save-state]");
  var saveText = root.querySelector("[data-save-text]");
  var timerEl = root.querySelector("[data-timer]");
  var timerBox = root.querySelector("[data-timer-box]");
  var answeredEl = root.querySelector("[data-answered]");
  var confirmBox = root.querySelector("[data-confirm]");
  // "Answer any N" theory questions: how many count, and the status line.
  var answerAny = parseInt(root.dataset.answerAny || "0", 10);
  var anyStatus = root.querySelector("[data-any-status]");
  var pendingKey = "aes-pending-" + attempt;
  // Answers saved under the name from before Exams was renamed from AMS.
  var legacyPendingKey = "ams-pending-" + attempt;
  var current = 0;
  var submitting = false;

  // ---------- One question at a time ----------

  function show(index) {
    current = Math.max(0, Math.min(sections.length - 1, index));
    sections.forEach(function (s, i) { s.hidden = i !== current; });
    navLinks.forEach(function (a, i) {
      a.dataset.current = i === current;
      if (i === current) a.setAttribute("aria-current", "step"); else a.removeAttribute("aria-current");
    });
    var section = sections[current];
    section.querySelector("[data-prev]").disabled = current === 0;
    section.querySelector("[data-next-label]").textContent =
      current === sections.length - 1 ? "Review and submit" : "Next question";
  }

  sections.forEach(function (s) {
    s.querySelector("[data-step-buttons]").hidden = false;
    s.querySelector("[data-prev]").addEventListener("click", function () { show(current - 1); });
    s.querySelector("[data-next]").addEventListener("click", function () {
      if (current === sections.length - 1) openConfirm(); else show(current + 1);
    });
  });
  navLinks.forEach(function (a, i) {
    a.addEventListener("click", function (e) { e.preventDefault(); show(i); });
  });

  // ---------- Answers ----------

  function stateOf(section) {
    var st = { question_id: section.dataset.question, flagged: section.querySelector("[data-flag]").checked };
    var text = section.querySelector("[data-text]");
    if (text) {
      st.text = text.value;
      st.answered = text.value.trim() !== "";
    } else {
      var chosen = section.querySelector('input[type="radio"]:checked');
      st.answer = chosen ? parseInt(chosen.value, 10) : null;
      st.answered = st.answer !== null;
    }
    return st;
  }

  // Written answers are formatted text (editor.js): count the words, not
  // the tags. Line breaks and list items separate words too.
  function words(html) {
    var doc = new DOMParser().parseFromString((html || "").replace(/<(br|\/p|\/div|\/li)>/gi, " $&"), "text/html");
    var t = doc.body.textContent.trim();
    return t ? t.split(/\s+/).length : 0;
  }

  // refreshNav updates the navigator, progress bar and word counts.
  function refreshNav() {
    var answered = 0, flagged = 0, theory = 0, theoryAnswered = 0;
    // Theory in units: an ungrouped question, or a group whose students
    // answer any N of it (it needs N answers, and more don't add).
    var units = {};
    sections.forEach(function (s, i) {
      var st = stateOf(s);
      if (st.answered) answered++;
      if (s.dataset.kind === "theory") {
        theory++;
        if (st.answered) theoryAnswered++;
        var key = s.dataset.group || "q" + i;
        var u = units[key] || (units[key] = { need: parseInt(s.dataset.groupAnswer || "1", 10), done: 0 });
        if (st.answered) u.done++;
      }
      if (st.flagged) flagged++;
      navLinks[i].dataset.answered = st.answered;
      navLinks[i].dataset.flagged = st.flagged;
      navLinks[i].setAttribute("aria-label", navLinks[i].dataset.label +
        (st.answered ? ", answered" : ", not answered") + (st.flagged ? ", flagged" : ""));
      segments[i].dataset.filled = st.answered;
      var count = s.querySelector("[data-words]");
      if (count) count.textContent = words(st.text);
    });
    answeredEl.textContent = answered;
    // Theory questions beyond the N to answer (a group's, then the
    // section's) aren't missing.
    var theoryNeed = 0, theoryDone = 0;
    Object.keys(units).forEach(function (k) {
      theoryNeed += units[k].need;
      theoryDone += Math.min(units[k].done, units[k].need);
    });
    if (answerAny > 0 && theoryNeed > answerAny) {
      theoryNeed = answerAny;
      theoryDone = Math.min(theoryDone, answerAny);
    }
    var missing = (sections.length - theory) - (answered - theoryAnswered) + (theoryNeed - theoryDone);
    if (answerAny > 0 && theory > answerAny) {
      anyStatus.querySelector("[data-any-count]").textContent = theoryAnswered;
      var over = theoryAnswered > answerAny;
      anyStatus.dataset.over = over;
      anyStatus.lastChild.textContent = over
        ? " theory answered: only your best " + answerAny + " count"
        : " of " + answerAny + " theory answered";
    }
    return { answered: answered, flagged: flagged, missing: missing };
  }

  function readPending() {
    try {
      var saved = localStorage.getItem(pendingKey) || localStorage.getItem(legacyPendingKey);
      localStorage.removeItem(legacyPendingKey);
      return JSON.parse(saved || "{}");
    } catch (e) { return {}; }
  }
  function writePending(p) {
    try { localStorage.setItem(pendingKey, JSON.stringify(p)); } catch (e) { /* private mode: keep in memory only */ }
  }
  var pending = readPending();

  function setSaveState(text, warn) {
    saveText.textContent = text;
    saveState.dataset.warn = !!warn;
  }

  var flushing = false;
  function flush() {
    var ids = Object.keys(pending);
    if (flushing || ids.length === 0) return;
    flushing = true;
    setSaveState("Saving…");
    var id = ids[0];
    var sent = pending[id];
    var body = { question_id: sent.question_id, flagged: sent.flagged };
    if ("text" in sent) body.text = sent.text; else body.answer = sent.answer;
    fetch("/attempts/" + attempt + "/answers", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "Accept": "application/json" },
      body: JSON.stringify(body)
    }).then(function (res) {
      flushing = false;
      if (res.ok) {
        // Keep it queued if it changed while saving.
        if (pending[id] === sent) delete pending[id];
        writePending(pending);
        if (Object.keys(pending).length) flush(); else setSaveState("All answers saved");
      } else if (res.status === 409) {
        submitNow(); // time is up or already submitted: let the server finish it
      } else {
        setSaveState("Not saved yet, retrying", true);
      }
    }).catch(function () {
      flushing = false;
      setSaveState("Offline: answers kept on this device", true);
    });
  }

  function queue(section) {
    var st = stateOf(section);
    pending[st.question_id] = st;
    writePending(pending);
    refreshNav();
  }

  form.addEventListener("change", function (e) {
    var section = e.target.closest("[data-question]");
    if (!section) return;
    queue(section);
    flush();
  });
  // Written answers save a moment after the student stops typing.
  var typing;
  form.addEventListener("input", function (e) {
    if (!e.target.matches("[data-text]")) return;
    queue(e.target.closest("[data-question]"));
    setSaveState("Typing…");
    clearTimeout(typing);
    typing = setTimeout(flush, 800);
  });
  window.addEventListener("online", flush);
  setInterval(flush, 5000);

  // ---------- Telling the invigilator ----------

  function ping(event) {
    fetch("/attempts/" + attempt + "/ping" + (event ? "?event=" + event : ""), {
      method: "POST", credentials: "same-origin", keepalive: true,
      headers: { "Accept": "application/json" }
    }).catch(function () { /* offline: the monitor shows that anyway */ });
  }
  // The check-in also says how long is left, so time the invigilator adds
  // shows without reloading. It resolves true if there's time left.
  function checkIn() {
    return fetch("/attempts/" + attempt + "/ping", {
      method: "POST", credentials: "same-origin", headers: { "Accept": "application/json" }
    }).then(function (res) { return res.ok ? res.json() : null; })
      .then(function (st) {
        if (!st || typeof st.seconds_left !== "number") return true;
        setTimeLeft(st.seconds_left);
        return st.open && st.seconds_left > 0;
      })
      .catch(function () { return true; /* offline: keep the countdown */ });
  }
  setInterval(checkIn, 15000);
  window.addEventListener("online", checkIn);
  document.addEventListener("visibilitychange", function () {
    if (!submitting) ping(document.hidden ? "left_page" : "returned");
  });

  // A reload also hides the page, so it sends "left the page" too. The tab
  // remembers when it unloaded; if the exam opens again in the same tab
  // straight away, it was only a reload and that alert is taken back. A
  // closed tab never comes back, so it still counts.
  var unloadKey = "aes-unloaded-" + attempt;
  try {
    var unloadedAt = parseInt(sessionStorage.getItem(unloadKey), 10);
    sessionStorage.removeItem(unloadKey);
    if (unloadedAt && Date.now() - unloadedAt < 30000) ping("reloaded");
  } catch (e) { /* storage blocked: the alert stays */ }
  window.addEventListener("pagehide", function () {
    if (submitting) return;
    try { sessionStorage.setItem(unloadKey, String(Date.now())); } catch (e) {}
  });

  // ---------- Timer ----------

  var endsAt = Date.now() + parseInt(root.dataset.secondsLeft, 10) * 1000;
  var addedEl = root.querySelector("[data-time-added]");
  var addedTimer;
  // setTimeLeft follows the server's clock; a jump of over half a minute is
  // time the invigilator added (or took back), so it's announced.
  function setTimeLeft(seconds) {
    var next = Date.now() + seconds * 1000;
    var added = Math.round((next - endsAt) / 60000);
    endsAt = next;
    if (added >= 1 && addedEl) {
      addedEl.textContent = "+" + added + " min added";
      addedEl.hidden = false;
      clearTimeout(addedTimer);
      addedTimer = setTimeout(function () { addedEl.hidden = true; }, 15000);
    }
    tick();
  }
  function pad(n) { return n < 10 ? "0" + n : "" + n; }
  var checkingEnd = false;
  function tick() {
    var left = Math.max(0, Math.round((endsAt - Date.now()) / 1000));
    var h = Math.floor(left / 3600), m = Math.floor((left % 3600) / 60), s = left % 60;
    timerEl.textContent = pad(h) + ":" + pad(m) + ":" + pad(s);
    timerBox.dataset.warn = left <= 300;
    // Time's up here: ask first, in case more time was just added.
    if (left === 0 && !checkingEnd && !submitting) {
      checkingEnd = true;
      checkIn().then(function (more) {
        checkingEnd = false;
        if (!more || endsAt <= Date.now()) submitNow();
      });
    }
  }
  tick();
  setInterval(tick, 1000);

  // ---------- Submitting ----------

  function submitNow() {
    if (submitting) return;
    submitting = true;
    try { localStorage.removeItem(pendingKey); } catch (e) { /* ignore */ }
    // The form carries every answer, so nothing waiting in the queue is lost.
    form.submit();
  }

  function openConfirm() {
    var counts = refreshNav();
    var gaps = confirmBox.querySelector("[data-confirm-gaps]");
    var unanswered = counts.missing;
    confirmBox.querySelector("[data-confirm-answered]").textContent = counts.answered;
    gaps.hidden = unanswered === 0 && counts.flagged === 0;
    gaps.textContent = unanswered + " not answered · " + counts.flagged + " flagged for review";
    confirmBox.hidden = false;
    confirmBox.querySelector("[data-cancel]").focus();
  }
  form.addEventListener("submit", function (e) {
    if (submitting) return;
    e.preventDefault();
    openConfirm();
  });
  confirmBox.querySelector("[data-cancel]").addEventListener("click", function () { confirmBox.hidden = true; });
  confirmBox.querySelector("[data-confirm-submit]").addEventListener("click", submitNow);
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape" && !confirmBox.hidden) confirmBox.hidden = true;
  });

  // Answers saved on this device but not yet sent: put them back on screen.
  Object.keys(pending).forEach(function (id) {
    var st = pending[id];
    var section = root.querySelector('[data-question="' + id + '"]');
    if (!section) return;
    if ("text" in st) {
      var t = section.querySelector("[data-text]");
      if (t) t.value = st.text;
    } else if (st.answer !== null && st.answer !== undefined) {
      var r = section.querySelector('input[type="radio"][value="' + st.answer + '"]');
      if (r) r.checked = true;
    }
    section.querySelector("[data-flag]").checked = !!st.flagged;
  });

  refreshNav();
  show(0);
  flush();
})();
