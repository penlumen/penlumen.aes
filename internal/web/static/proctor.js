// Camera, sound and screen monitoring, for exams that turn it on.
//
// Everything runs on the student's computer. The camera (with its sound)
// and the screen are recorded in short pieces kept in memory; only when
// something looks wrong (leaving the page, talking or noise, a device being
// turned off) are the seconds before and after sent, as video. Otherwise
// nothing is sent, except one photo of the student when they first start,
// and, while an invigilator is watching live, a small picture of the camera
// and screen about once a second (shown, never kept).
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
  var CLIP_PIECE = 10000;      // video kept in memory, in pieces this long
  var CLIP_AFTER = 10000;      // recorded after an alert
  var CLIP_GAP = 30000;        // at most one clip every 30 seconds
  var LIVE_EVERY = 1000;       // a live picture this often while watched
  var LIVE_ASK = 4;            // otherwise, ask every 4 × LIVE_EVERY

  function supported() {
    return !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia && navigator.mediaDevices.getDisplayMedia);
  }

  // Ask for all three. The screen must be the whole screen, not one window.
  function share() {
    var media, screen;
    return navigator.mediaDevices.getUserMedia({ video: { width: 640 }, audio: true })
      .then(function (s) {
        media = s;
        // A few frames a second is plenty to see what's on screen, and keeps
        // the recording small.
        return navigator.mediaDevices.getDisplayMedia({
          video: { displaySurface: "monitor", width: { max: 1280 }, frameRate: { ideal: 5, max: 10 } }, audio: false
        });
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
        // Without "?shared=1", so a reload comes back to the start page to
        // share again (a reload stops the sharing).
        history.replaceState(null, "", got.res.url.split("?")[0]);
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

  // ---------- Clips ----------

  // Each of the camera (with its sound) and the screen is recorded in
  // pieces of CLIP_PIECE, each a whole file; only the last one is kept, in
  // memory. On an alert, that piece (the seconds before) and the current one,
  // carried on for CLIP_AFTER, are sent.
  function clipOptions(source) {
    var types = source === "camera"
      ? ["video/webm;codecs=vp8,opus", "video/webm", "video/mp4"]
      : ["video/webm;codecs=vp8", "video/webm", "video/mp4"];
    var o = { videoBitsPerSecond: source === "camera" ? 250000 : 300000 };
    if (source === "camera") o.audioBitsPerSecond = 32000;
    for (var i = 0; i < types.length; i++) {
      if (MediaRecorder.isTypeSupported && MediaRecorder.isTypeSupported(types[i])) {
        o.mimeType = types[i];
        break;
      }
    }
    return o;
  }
  function sendClip(source, reason, blob) {
    if (!blob || !blob.size) return;
    fetch("/attempts/" + attempt + "/recording?source=" + source + "&reason=" + reason, {
      method: "POST", credentials: "same-origin", body: blob,
      headers: { "Content-Type": blob.type || "video/webm", "Accept": "application/json" }
    }).catch(function () {});
  }
  var clippers = {};
  function recordClips(source, stream) {
    if (!window.MediaRecorder || !live(stream, "video")) return;
    var c = { source: source, stream: stream, recorder: null, before: null };
    clippers[source] = c;
    function piece() {
      if (clippers[source] !== c || !live(stream, "video")) { c.recorder = null; return; }
      var r, chunks = [];
      try { r = new MediaRecorder(stream, clipOptions(source)); } catch (e) { c.recorder = null; return; }
      r.ondataavailable = function (e) { if (e.data && e.data.size) chunks.push(e.data); };
      r.onstop = function () {
        clearTimeout(r.timer);
        var blob = new Blob(chunks, { type: (r.mimeType || "video/webm").split(";")[0] });
        if (r.keep) {
          sendClip(source, r.keep, c.before);
          sendClip(source, r.keep, blob);
          c.before = null;
        } else {
          c.before = blob;
        }
        piece();
      };
      try { r.start(); } catch (e) { c.recorder = null; return; }
      c.recorder = r;
      r.timer = setTimeout(function () { if (r.state === "recording") r.stop(); }, CLIP_PIECE);
    }
    piece();
  }
  // keepClips: something looked wrong, so the seconds before and after are
  // sent. A device that was just turned off sends what it recorded last.
  var lastClip = 0;
  function keepClips(reason) {
    var now = Date.now();
    if (now - lastClip < CLIP_GAP) return;
    lastClip = now;
    Object.keys(clippers).forEach(function (source) {
      var c = clippers[source], r = c.recorder;
      if (r && r.state === "recording" && !r.keep) {
        r.keep = reason;
        clearTimeout(r.timer);
        r.timer = setTimeout(function () { if (r.state === "recording") r.stop(); }, CLIP_AFTER);
      } else if (!r && c.before) {
        sendClip(source, reason, c.before);
        c.before = null;
      }
    });
  }

  // ---------- Photos and live pictures ----------

  function picture(video, width, quality, done) {
    if (!video.videoWidth) { done(null); return; }
    var scale = Math.min(1, width / video.videoWidth);
    var canvas = document.createElement("canvas");
    canvas.width = Math.round(video.videoWidth * scale);
    canvas.height = Math.round(video.videoHeight * scale);
    canvas.getContext("2d").drawImage(video, 0, 0, canvas.width, canvas.height);
    canvas.toBlob(done, "image/jpeg", quality);
  }

  // One photo of the student at the start, to check who is sitting it.
  function startPhoto() {
    picture(camVideo, PHOTO_WIDTH, 0.6, function (blob) {
      if (!blob) return;
      fetch("/attempts/" + attempt + "/snapshot?source=camera&reason=start", {
        method: "POST", credentials: "same-origin", body: blob,
        headers: { "Content-Type": "image/jpeg", "Accept": "application/json" }
      }).catch(function () {});
    });
  }

  // Live view: ask now and then whether an invigilator is watching; while
  // one is, send a small picture of the camera and of the screen each second.
  var watched = false, liveBusy = false, liveTicks = 0;
  function sendLive(source, blob) {
    return fetch("/attempts/" + attempt + "/live?source=" + source, {
      method: "POST", credentials: "same-origin", body: blob || "",
      headers: { "Content-Type": "image/jpeg", "Accept": "application/json" }
    }).then(function (res) { return res.ok ? res.json() : { watching: false }; })
      .then(function (st) { watched = !!st.watching; })
      .catch(function () { watched = false; });
  }
  setInterval(function () {
    if (!current || liveBusy) return;
    liveTicks++;
    if (!watched && liveTicks % LIVE_ASK !== 0) return;
    liveBusy = true;
    if (!watched) {
      sendLive("camera", null).then(function () { liveBusy = false; });
      return;
    }
    picture(camVideo, 320, 0.5, function (cam) {
      picture(screenVideo, 960, 0.5, function (scr) {
        Promise.all([
          live(current.media, "video") ? sendLive("camera", cam) : null,
          live(current.screen, "video") ? sendLive("screen", scr) : null
        ]).then(function () { liveBusy = false; });
      });
    });
  }, LIVE_EVERY);

  function live(stream, kind) {
    return !!stream && stream.getTracks().some(function (t) { return t.kind === kind && t.readyState === "live"; });
  }

  function lost(kind) {
    event(kind);
    // Let the stopped recording finish first, so it's sent too.
    setTimeout(function () { keepClips(kind); }, 600);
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
        keepClips("noise");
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
    recordClips("camera", s.media);
    recordClips("screen", s.screen);
    event("monitoring_on");
    if (firstTime) {
      firstTime = false;
      setTimeout(startPhoto, 1500);
    }
  }

  function ask(statusEl) {
    statusEl.textContent = "Waiting for your browser…";
    share().then(function (s) { statusEl.textContent = ""; start(s); })
      .catch(function (err) { statusEl.textContent = explain(err); });
  }

  // Leaving the page: the screen recording shows where they went.
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) setTimeout(function () { if (document.hidden) keepClips("left_page"); }, 1500);
  });

  gateBtn.addEventListener("click", function () { ask(gateStatus); });
  bannerBtn.addEventListener("click", function () { ask(banner.querySelector("[data-proctor-banner-status]")); });

  // Shared on the start page: carry on with it, without asking again.
  var handed = window.amsShared;
  window.amsShared = null;
  if (handed && live(handed.media, "video") && live(handed.media, "audio") && live(handed.screen, "video")) {
    start(handed);
  } else {
    // Everything must be on to see the questions: first time, or back
    // without sharing on the start page (an ordinary start, or the address
    // typed in).
    gate.hidden = false;
    if (!firstTime) event("screen_off");
  }
})();
