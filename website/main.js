(function () {
  var root = document.documentElement;
  var toggle = document.getElementById("theme-toggle");
  var saved = null;
  try { saved = localStorage.getItem("cb-theme"); } catch (e) {}

  function effectiveTheme() {
    if (saved === "light" || saved === "dark") return saved;
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }

  function applyTheme(theme) {
    root.setAttribute("data-theme", theme);
    if (toggle) toggle.setAttribute("aria-label", theme === "dark" ? "Switch to light theme" : "Switch to dark theme");
  }

  applyTheme(effectiveTheme());

  if (toggle) {
    toggle.addEventListener("click", function () {
      saved = effectiveTheme() === "dark" ? "light" : "dark";
      try { localStorage.setItem("cb-theme", saved); } catch (e) {}
      applyTheme(saved);
    });
  }

  var navToggle = document.getElementById("nav-toggle");
  var nav = document.getElementById("main-nav");
  if (navToggle && nav) {
    navToggle.addEventListener("click", function () {
      var open = nav.classList.toggle("open");
      navToggle.setAttribute("aria-expanded", String(open));
      navToggle.setAttribute("aria-label", open ? "Close menu" : "Open menu");
    });
    nav.addEventListener("click", function (event) {
      if (event.target && event.target.tagName === "A") {
        nav.classList.remove("open");
        navToggle.setAttribute("aria-expanded", "false");
        navToggle.setAttribute("aria-label", "Open menu");
      }
    });
  }
})();
