// First paint: the statistics panel as last shown (07-stats.js saves it on
// page hide); the app scripts replace it with live data. Loaded right after
// #stats-block, before every other script, so a loaded CPU that delays the
// app scripts by seconds no longer delays the panel.
(function () {
  try {
    var snap = JSON.parse(localStorage.getItem("supercli.statsHTML.v1") || "null");
    var box = document.getElementById("stats-block");
    if (snap && snap.h && box) {
      box.innerHTML = snap.h;
      box.dataset.statsSession = "__boot__";
      box.dataset.statsBoot = snap.s || "";
    }
  } catch (e) {}
})();
