// "Use camera" on a written assessment's page: photograph the marked script
// page by page; the photos are sent with the form like chosen files.
(function () {
  var form = document.querySelector("[data-scan-form]");
  if (!form) return;
  var input = form.querySelector('input[type="file"][name="script"]');
  var openBtn = form.querySelector("[data-scan-open]");
  var panel = form.querySelector("[data-scan-panel]");
  var video = panel.querySelector("video");
  var pick = panel.querySelector("[data-scan-camera]");
  var shoot = panel.querySelector("[data-scan-capture]");
  var done = panel.querySelector("[data-scan-close]");
  var thumbs = form.querySelector("[data-scan-thumbs]");
  var problem = panel.querySelector("[data-scan-problem]");
  var max = Number(form.getAttribute("data-max-pages")) || 20;
  var stream = null;
  var shots = [];

  function say(text) {
    problem.textContent = text;
    problem.hidden = !text;
  }

  // Capture works once the camera's picture has arrived.
  video.addEventListener("loadedmetadata", function () { shoot.disabled = false; });

  function stop() {
    shoot.disabled = true;
    if (stream) stream.getTracks().forEach(function (t) { t.stop(); });
    stream = null;
    video.srcObject = null;
  }

  function start(deviceId) {
    stop();
    var video_ = deviceId
      ? { deviceId: { exact: deviceId }, width: { ideal: 2480 }, height: { ideal: 3508 } }
      : { facingMode: { ideal: "environment" }, width: { ideal: 2480 }, height: { ideal: 3508 } };
    return navigator.mediaDevices.getUserMedia({ video: video_, audio: false }).then(function (s) {
      stream = s;
      video.srcObject = s;
      say("");
      return navigator.mediaDevices.enumerateDevices();
    }).then(function (devices) {
      var cams = devices.filter(function (d) { return d.kind === "videoinput"; });
      var current = stream.getVideoTracks()[0].getSettings().deviceId;
      pick.replaceChildren();
      cams.forEach(function (d, i) {
        var o = document.createElement("option");
        o.value = d.deviceId;
        o.textContent = d.label || "Camera " + (i + 1);
        o.selected = d.deviceId === current;
        pick.append(o);
      });
      pick.hidden = cams.length < 2;
    }).catch(function (err) {
      say(err && err.name === "NotAllowedError"
        ? "The camera was blocked. Allow it in the browser's address bar, then try again."
        : "The camera couldn't start. Check that one is connected and not in use by another program.");
    });
  }

  function render() {
    thumbs.replaceChildren();
    shots.forEach(function (file, i) {
      var li = document.createElement("li");
      li.className = "relative";
      var img = document.createElement("img");
      img.src = URL.createObjectURL(file);
      img.alt = "Captured page " + (i + 1);
      img.className = "h-24 w-auto rounded-md border border-line object-cover";
      var x = document.createElement("button");
      x.type = "button";
      x.className = "absolute -right-1.5 -top-1.5 flex size-6 items-center justify-center rounded-full bg-danger text-xs text-white";
      x.setAttribute("aria-label", "Remove captured page " + (i + 1));
      x.textContent = "×";
      x.addEventListener("click", function () {
        shots.splice(i, 1);
        render();
      });
      var n = document.createElement("span");
      n.className = "absolute bottom-1 left-1 rounded bg-black/60 px-1 text-[11px] text-white";
      n.textContent = String(i + 1);
      li.append(img, n, x);
      thumbs.append(li);
    });
    shoot.textContent = "Capture page " + (shots.length + 1);
  }

  openBtn.addEventListener("click", function () {
    if (!window.isSecureContext || !navigator.mediaDevices) {
      panel.hidden = false;
      say("The camera only works on Exams' secure address (https://) or on the computer running Exams. Open Exams there, or choose photos instead.");
      return;
    }
    panel.hidden = false;
    start();
  });
  pick.addEventListener("change", function () { start(pick.value); });
  done.addEventListener("click", function () {
    stop();
    panel.hidden = true;
  });

  shoot.addEventListener("click", function () {
    if (!stream || !video.videoWidth) return;
    if (shots.length + input.files.length >= max) {
      say("A script can have up to " + max + " pages.");
      return;
    }
    // An A4 page, portrait (210 × 297): the middle of the camera's picture,
    // as the preview shows it.
    var vw = video.videoWidth, vh = video.videoHeight, a4 = 210 / 297;
    var sw = vw, sh = vh;
    if (vw / vh > a4) sw = Math.round(vh * a4);
    else sh = Math.round(vw / a4);
    var canvas = document.createElement("canvas");
    canvas.width = sw;
    canvas.height = sh;
    canvas.getContext("2d").drawImage(video, (vw - sw) / 2, (vh - sh) / 2, sw, sh, 0, 0, sw, sh);
    canvas.toBlob(function (blob) {
      shots.push(new File([blob], "page-" + (shots.length + 1) + ".jpg", { type: "image/jpeg" }));
      render();
    }, "image/jpeg", 0.85);
  });

  // Captured pages go with the form, after any chosen files.
  form.addEventListener("submit", function () {
    if (!shots.length) return;
    var all = new DataTransfer();
    Array.prototype.forEach.call(input.files, function (f) { all.items.add(f); });
    shots.forEach(function (f) { all.items.add(f); });
    input.files = all.files;
    stop();
  });
})();
