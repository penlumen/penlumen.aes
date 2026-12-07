// The assessment form: picking a class shows that class's subjects and its
// branch's terms (from the school portal), with the current term chosen.
(function () {
  "use strict";
  var form = document.querySelector("[data-assessment-form]");
  var dataEl = document.getElementById("class-data");
  if (!form || !dataEl) return;

  // The Config Key box shows only when Safe Exam Browser is required.
  var sebSwitch = form.querySelector('[name="require_seb"]');
  var sebKeys = form.querySelector("[data-seb-keys]");
  if (sebSwitch && sebKeys) {
    sebSwitch.addEventListener("change", function () { sebKeys.hidden = !sebSwitch.checked; });
  }

  // The example report marks and minutes follow the type.
  var kindSel = form.querySelector("[data-kind]");
  if (kindSel) {
    kindSel.addEventListener("change", function () {
      var hint = { ca: "40", exam: "60", both: "100" }[kindSel.value] || "40";
      form.querySelectorAll("[data-kind-hint]").forEach(function (i) { i.placeholder = "e.g. " + hint; });
    });
  }

  var byClass = JSON.parse(dataEl.textContent || "{}");
  var classSel = form.querySelector("[data-class]");
  var subjectSel = form.querySelector("[data-subject]");
  var termSel = form.querySelector("[data-term]");

  function option(value, label, selected) {
    var o = document.createElement("option");
    o.value = value;
    o.textContent = label;
    o.selected = !!selected;
    return o;
  }

  // Picking a branch offers only its classes (named without the branch).
  // The branch picker is only there when the school has more than one
  // branch. (Class options carry data-branch too, so match the select only.)
  var branchSel = form.querySelector("select[data-branch]");
  function filterClasses() {
    if (!branchSel) return;
    var branch = branchSel.value;
    Array.prototype.forEach.call(classSel.options, function (o) {
      if (!o.value) return;
      var other = branch !== "" && o.dataset.branch !== branch;
      o.hidden = other;
      o.disabled = other;
      if (branch !== "") o.textContent = o.dataset.name;
    });
    var picked = classSel.selectedOptions[0];
    if (picked && picked.disabled) {
      classSel.value = "";
      classSel.dispatchEvent(new Event("change"));
    }
  }
  if (branchSel) {
    var fullNames = Array.prototype.map.call(classSel.options, function (o) { return o.textContent; });
    branchSel.addEventListener("change", function () {
      Array.prototype.forEach.call(classSel.options, function (o, i) { o.textContent = fullNames[i]; });
      filterClasses();
    });
    filterClasses();
  }

  classSel.addEventListener("change", function () {
    var info = byClass[classSel.value];
    var subject = subjectSel.value;
    subjectSel.replaceChildren(option("", info ? "Choose a subject…" : "Choose a class first"));
    subjectSel.disabled = !info;
    termSel.replaceChildren();
    if (!info) return;
    (info.subjects || []).forEach(function (s) {
      subjectSel.append(option(s, s, s === subject));
    });
    (info.terms || []).forEach(function (t) {
      termSel.append(option(t.UUID, t.Label + (t.Current ? " (current)" : ""), t.Current));
    });
  });
})();

// CBT or Written: show the settings that apply to the format picked.
(function () {
  var radios = document.querySelectorAll("[data-format]");
  if (!radios.length) return;
  var button = document.querySelector("[data-submit-label]");
  function update() {
    var written = document.querySelector("[data-format]:checked").value === "written";
    document.querySelectorAll("[data-cbt-only]").forEach(function (el) { el.hidden = written; });
    document.querySelectorAll("[data-written-only]").forEach(function (el) { el.hidden = !written; });
    var keys = document.querySelector("[data-seb-keys]");
    var seb = document.querySelector('input[name="require_seb"]');
    if (keys) keys.hidden = written || !(seb && seb.checked);
    if (button) button.textContent = written ? "Create and record scores" : "Create and add questions";
  }
  radios.forEach(function (r) { r.addEventListener("change", update); });
  update();
})();
