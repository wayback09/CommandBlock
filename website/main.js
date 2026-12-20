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

  var copyButton = document.getElementById("copy-command");
  if (copyButton) {
    copyButton.addEventListener("click", function () {
      var command = copyButton.getAttribute("data-command") || "";
      var original = copyButton.textContent;
      function done(ok) {
        copyButton.textContent = ok ? "Copied" : "Copy failed";
        setTimeout(function () { copyButton.textContent = original; }, 1800);
      }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(command).then(function () { done(true); }, function () { done(false); });
      } else {
        done(false);
      }
    });
  }

  var revealed = document.querySelectorAll(".reveal");
  if (!revealed.length) return;
  if (!("IntersectionObserver" in window) || (window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches)) {
    revealed.forEach(function (el) { el.classList.add("is-visible"); });
    return;
  }
  var observer = new IntersectionObserver(function (entries) {
    entries.forEach(function (entry) {
      if (entry.isIntersecting) {
        entry.target.classList.add("is-visible");
        observer.unobserve(entry.target);
      }
    });
  }, { threshold: 0.12, rootMargin: "0px 0px -40px 0px" });
  revealed.forEach(function (el) { observer.observe(el); });
})();
