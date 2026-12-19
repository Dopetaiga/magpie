// Apply the saved theme and text size (boot.js) before styles first apply.
// A theme requested by the page's address takes precedence. Waiting for
// app.js at the foot of the page let the header paint in the system theme
// and default size first, then change as the page loaded.
(function () {
  var root = document.documentElement, data = root.dataset;
  var asked = new URLSearchParams(location.search).get("theme");
  var prefs = window.bootPrefs;
  var saved = prefs && prefs.theme;
  var theme = asked || (saved && saved !== "system" ? saved : "");
  if (theme) data.theme = theme;
  if (prefs) {
    if (prefs.colorblind) data.colorblind = "1";
    if (prefs.reduceMotion) data.motion = "reduce";
    if (prefs.noBird) data.bird = "off";
    root.style.setProperty("--zoom", prefs.web ? 1 : (prefs.textSize || 100) / 100);
  }

  // Settings' Reduce motion (#3813) applies the stylesheets' reduced-motion
  // rules, their media set to all and back. calm() in app.js follows it.
  var held = [];
  window.holdStill = function (on) {
    if (on) data.motion = "reduce"; else delete data.motion;
    held.forEach(function (h) { h[0].mediaText = h[1]; });
    held = [];
    if (on) [].forEach.call(document.styleSheets, window.holdStill.addSheet);
  };
  // A lazy module can add its sheet after layout.js applied the setting.
  window.holdStill.addSheet = function (sheet) {
    if (data.motion !== "reduce") return;
    for (var i = 0, rules = sheet.cssRules; i < rules.length; i++) {
      var media = rules[i].media;
      if (media && /reduced-motion: *reduce/.test(media.mediaText)) {
        held.push([media, media.mediaText]);
        media.mediaText = "all";
      }
    }
  };
})();
