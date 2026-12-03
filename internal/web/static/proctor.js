// Camera, sound and screen monitoring, for exams that turn it on.
//
// Everything runs on the student's computer. The camera and screen are only
// turned into a photo when something looks wrong (leaving the page, talking
// or noise, a device being turned off), plus one photo of the student when
// they first start. Sound is measured for loudness, and only when talking or
// noise is heard is a short recording sent: the few seconds before it (kept
// in memory, never sent otherwise) and the seconds after.
(function () {
  "use strict";

  // Talking is bursty (quiet between words), so noise is "loud for enough of
  // the last few seconds", not "loud without a break". Measured on a laptop
  // mic: silence ≈ 0.001–0.004, speech ≈ 0.02–0.28 (RMS, 0–1).
  var NOISE_LEVEL = 0.03;      // a reading this loud counts as talking
  var NOISE_WINDOW = 15;       // readings kept (every 200 ms: the last 3 s)
  var NOISE_LOUD = 6;          // loud readings in the window that raise an alert
  var NOISE_EVERY = 60000;     // at most one noise alert a minute
  var PHOTO_WIDTH = 640;
  var SOUND_PIECE = 5000;      // sound kept in memory, in pieces this long
  var SOUND_AFTER = 15000;     // recorded after talking or noise is heard

  function supported() {
    return !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia && navigator.mediaDevices.getDisplayMedia);
  }

  // Ask for all three. The screen must be the whole screen, not one window.
  function share() {
    var media, screen;
    return navigator.mediaDevices.getUserMedia({ video: { width: 640 }, audio: true })
      .then(function (s) {
        media = s;
        return navigator.mediaDevices.getDisplayMedia({ video: { displaySurface: "monitor" }, audio: false });
      })
      .then(function (s) {
        screen = s;
        var surface = s.getVideoTracks()[0].getSettings().displaySurface;
        if (surface && surface !== "monitor") {
          stop(s);
          stop(media);
          throw new Error("whole-screen");
        }
        return { media: media, screen: screen };
      })
      .catch(function (err) {
        stop(media);
        stop(screen);
        throw err;
      });
  }

  function stop(stream) {
    if (stream) stream.getTracks().forEach(function (t) { t.stop(); });
  }

  function explain(err) {
    if (!supported()) return "This browser can't share a camera and screen. Use Chrome, Edge or Firefox on a computer.";
    if (err && err.message === "whole-screen") return "Share your entire screen, not a window or tab.";
    if (err && err.name === "NotAllowedError") return "Access was refused. Allow the camera, microphone and screen when your browser asks.";
    if (err && err.name === "NotFoundError") return "No camera or microphone was found. Plug one in, or ask your invigilator.";
    return "Couldn't start the camera, microphone or screen. Close other apps using the camera and try again.";
  }

  // ---------- The start page: share once, before starting ----------
  //
  // Sharing here is what the exam uses: Start opens the exam in this same
  // page (fetched, not navigated to), so the camera, microphone and screen
  // carry on and the student isn't asked a second time.

  var check = document.querySelector("[data-proctor-check]");
  if (check) {
    var startBtn = document.querySelector("[data-proctor-gate]");
    var startForm = startBtn.form;
    var status = document.querySelector("[data-proctor-status]");
    var preview = document.querySelector("[data-proctor-preview]");
    var shared = null;
    if (!supported()) {
      status.textContent = explain();
      check.disabled = true;
    }
    function stopped() {
      if (!shared) return;
      stop(shared.media);
      stop(shared.screen);
      shared = null;
      preview.hidden = true;
      startBtn.disabled = true;
      check.hidden = false;
      status.textContent = "Sharing stopped. Share again to start.";
      status.dataset.ok = "false";
    }
    check.addEventListener("click", function () {
      status.textContent = "Waiting for your browser…";
      share().then(function (s) {
        shared = s;
        preview.srcObject = s.media;
        preview.hidden = false;
        check.hidden = true;
        status.textContent = "Camera, microphone and screen are shared. Keep them on while you write. You can start.";
        status.dataset.ok = "true";
        startBtn.disabled = false;
        s.media.getTracks().concat(s.screen.getTracks()).forEach(function (t) { t.addEventListener("ended", stopped); });
      }).catch(function (err) {
        status.textContent = explain(err);
        status.dataset.ok = "false";
      });
    });
    startForm.addEventListener("submit", function (e) {
      if (!shared || !window.fetch || !window.DOMParser) return; // an ordinary start
      e.preventDefault();
      startBtn.disabled = true;
      fetch(startForm.action, {
        method: "POST", credentials: "same-origin",
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
        body: new URLSearchParams(new FormData(startForm)).toString()
      }).then(function (res) {
        return res.text().then(function (html) { return { res: res, html: html }; });
      }).then(function (got) {
        var doc = new DOMParser().parseFromString(got.html, "text/html");
        if (!got.res.ok || !doc.querySelector("[data-exam][data-proctor]")) {
          // Not the exam (an error, or the rules again): show what came back.
          stop(shared.media);
          stop(shared.screen);
          location.href = got.res.url;
          return;
        }
        // Hand the shared camera, microphone and screen to the exam page.
        window.amsShared = shared;
        history.replaceState(null, "", got.res.url);
        document.title = doc.title;
        var body = document.importNode(doc.body, true);
        document.body.replaceWith(body);
        // Scripts brought in this way don't run: put in fresh ones, in order.
        Array.prototype.forEach.call(body.querySelectorAll("script"), function (old) {
          var fresh = document.createElement("script");
          Array.prototype.forEach.call(old.attributes, function (a) { fresh.setAttribute(a.name, a.value); });
          fresh.async = false;
          fresh.textContent = old.textContent;
          old.replaceWith(fresh);
        });
      }).catch(function () {
        startBtn.disabled = false;
        startForm.submit(); // offline or similar: start the ordinary way
      });
    });
    return;
  }

  // ---------- The exam page ----------

  var root = document.querySelector("[data-exam][data-proctor]");
  if (!root) return;
  var attempt = root.dataset.attempt;
  var firstTime = root.dataset.monitored !== "true";
  var gate = root.querySelector("[data-proctor-overlay]");
  var gateBtn = root.querySelector("[data-proctor-share]");
  var gateStatus = root.querySelector("[data-proctor-overlay-status]");
  var banner = root.querySelector("[data-proctor-banner]");
  var bannerBtn = root.querySelector("[data-proctor-reshare]");
  var selfView = root.querySelector("[data-proctor-self]");
  var camVideo = document.createElement("video");
  var screenVideo = document.createElement("video");
  [camVideo, screenVideo].forEach(function (v) { v.muted = true; v.playsInline = true; });
  var current = null;
  var noiseTimer = null, lastNoise = 0, recent = [];

  // Alerts go one at a time, in order, and wait while the connection is
  // down: "sharing stopped" then "sharing again" must both arrive, and in
  // that order, for the monitor to show the right state.
  var unsent = [], sending = false;
  function event(kind) {
    unsent.push(kind);
    sendEvents();
  }
  function sendEvents() {
    if (sending || unsent.length === 0) return;
    sending = true;
    fetch("/attempts/" + attempt + "/ping?event=" + unsent[0], {
      method: "POST", credentials: "same-origin", keepalive: true, headers: { "Accept": "application/json" }
    }).then(function (res) {
      sending = false;
      if (res.status < 500) { unsent.shift(); sendEvents(); }
    }).catch(function () { sending = false; });
  }
  window.addEventListener("online", sendEvents);
  setInterval(sendEvents, 10000);

  // ---------- Sound recordings ----------

  // The sound is recorded in short pieces, each a whole file; only the last
  // one is kept, in memory. When talking or noise is heard, that piece (the
  // seconds before) and the current one, carried on for SOUND_AFTER, are
  // sent.
  var recorder = null, soundBefore = null;
  function recordingOptions() {
    var types = ["audio/webm;codecs=opus", "audio/webm", "audio/ogg;codecs=opus", "audio/mp4"];
    for (var i = 0; i < types.length; i++) {
      if (MediaRecorder.isTypeSupported && MediaRecorder.isTypeSupported(types[i])) {
        return { mimeType: types[i], audioBitsPerSecond: 32000 };
      }
    }
    return { audioBitsPerSecond: 32000 };
  }
  function sendSound(blob) {
    if (!blob || !blob.size) return;
    fetch("/attempts/" + attempt + "/recording?reason=noise", {
      method: "POST", credentials: "same-origin", body: blob,
      headers: { "Content-Type": blob.type || "audio/webm", "Accept": "application/json" }
    }).catch(function () {});
  }
  function recordSound(stream) {
    if (!window.MediaRecorder || stream.getAudioTracks().length === 0) return;
    var audio = new MediaStream(stream.getAudioTracks());
    soundBefore = null;
    function piece() {
      if (!current || current.media !== stream || !live(stream, "audio")) { recorder = null; return; }
      var r, chunks = [];
      try { r = new MediaRecorder(audio, recordingOptions()); } catch (e) { recorder = null; return; }
      r.ondataavailable = function (e) { if (e.data && e.data.size) chunks.push(e.data); };
      r.onstop = function () {
        var blob = new Blob(chunks, { type: (r.mimeType || "audio/webm").split(";")[0] });
        if (r.keep) {
          sendSound(soundBefore);
          sendSound(blob);
          soundBefore = null;
        } else {
          soundBefore = blob;
        }
        piece();
      };
      r.start();
      recorder = r;
      r.timer = setTimeout(function () { if (r.state === "recording") r.stop(); }, SOUND_PIECE);
    }
    piece();
  }
  // keepSound: talking or noise was heard, so this piece is kept and sent.
  function keepSound() {
    var r = recorder;
    if (!r || r.keep || r.state !== "recording") return;
    r.keep = true;
    clearTimeout(r.timer);
    r.timer = setTimeout(function () { if (r.state === "recording") r.stop(); }, SOUND_AFTER);
  }

  function photo(video, source, reason) {
    if (!video.videoWidth) return;
    var scale = Math.min(1, PHOTO_WIDTH / video.videoWidth);
    var canvas = document.createElement("canvas");
    canvas.width = Math.round(video.videoWidth * scale);
    canvas.height = Math.round(video.videoHeight * scale);
    canvas.getContext("2d").drawImage(video, 0, 0, canvas.width, canvas.height);
    canvas.toBlob(function (blob) {
      if (!blob) return;
      fetch("/attempts/" + attempt + "/snapshot?source=" + source + "&reason=" + reason, {
        method: "POST", credentials: "same-origin", body: blob,
        headers: { "Content-Type": "image/jpeg", "Accept": "application/json" }
      }).catch(function () {});
    }, "image/jpeg", 0.6);
  }

  // Something looked wrong: one photo of the student, one of the screen.
  function evidence(reason) {
    if (current && live(current.media, "video")) photo(camVideo, "camera", reason);
    if (current && live(current.screen, "video")) photo(screenVideo, "screen", reason);
  }

  function live(stream, kind) {
    return !!stream && stream.getTracks().some(function (t) { return t.kind === kind && t.readyState === "live"; });
  }

  function lost(kind) {
    event(kind);
    evidence(kind);
    banner.hidden = false;
  }

  function listenForNoise(stream) {
    var Ctx = window.AudioContext || window.webkitAudioContext;
    if (!Ctx) return;
    var ctx = new Ctx();
    var analyser = ctx.createAnalyser();
    analyser.fftSize = 1024;
    ctx.createMediaStreamSource(stream).connect(analyser);
    var data = new Float32Array(analyser.fftSize);
    clearInterval(noiseTimer);
    noiseTimer = setInterval(function () {
      analyser.getFloatTimeDomainData(data);
      var sum = 0;
      for (var i = 0; i < data.length; i++) sum += data[i] * data[i];
      var level = Math.sqrt(sum / data.length);
      recent.push(level >= NOISE_LEVEL);
      if (recent.length > NOISE_WINDOW) recent.shift();
      var loud = recent.filter(Boolean).length;
      var now = Date.now();
      if (loud >= NOISE_LOUD && now - lastNoise >= NOISE_EVERY) {
        lastNoise = now;
        recent = [];
        event("noise");
        evidence("noise");
        keepSound();
      }
    }, 200);
  }

  function start(s) {
    current = s;
    camVideo.srcObject = s.media;
    screenVideo.srcObject = s.screen;
    camVideo.play().catch(function () {});
    screenVideo.play().catch(function () {});
    selfView.srcObject = s.media;
    selfView.parentElement.hidden = false;
    gate.hidden = true;
    banner.hidden = true;
    s.media.getVideoTracks().forEach(function (t) { t.addEventListener("ended", function () { lost("camera_off"); }); });
    s.media.getAudioTracks().forEach(function (t) { t.addEventListener("ended", function () { lost("mic_off"); }); });
    s.screen.getVideoTracks().forEach(function (t) { t.addEventListener("ended", function () { lost("screen_off"); }); });
    listenForNoise(s.media);
    recordSound(s.media);
    event("monitoring_on");
    if (firstTime) {
      firstTime = false;
      // One photo of the student at the start, to check who is sitting it.
      setTimeout(function () { photo(camVideo, "camera", "start"); }, 1500);
    }
  }

  function ask(statusEl) {
    statusEl.textContent = "Waiting for your browser…";
    share().then(function (s) { statusEl.textContent = ""; start(s); })
      .catch(function (err) { statusEl.textContent = explain(err); });
  }

  // Leaving the page: the screen shows where they went.
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) setTimeout(function () { if (document.hidden) evidence("left_page"); }, 1500);
  });

  gateBtn.addEventListener("click", function () { ask(gateStatus); });
  bannerBtn.addEventListener("click", function () { ask(banner.querySelector("[data-proctor-banner-status]")); });

  // Shared on the start page: carry on with it, without asking again.
  var handed = window.amsShared;
  window.amsShared = null;
  if (handed && live(handed.media, "video") && live(handed.media, "audio") && live(handed.screen, "video")) {
    start(handed);
  } else if (firstTime) {
    // Before writing anything, everything must be on.
    gate.hidden = false;
  } else {
    // Back after a reload or a crash: keep writing, but sharing has stopped.
    banner.hidden = false;
    event("screen_off");
  }
})();
