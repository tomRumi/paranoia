// Bootstrap's colour mode follows the app's: [data-theme] on <html> when set, else the system setting (the same rule as app.css), now and whenever either changes.
// Loaded in <head>, so the first paint is right.
(function () {
  var root = document.documentElement, mq = window.matchMedia('(prefers-color-scheme: dark)');
  function apply() {
    var m = root.getAttribute('data-theme') || (mq.matches ? 'dark' : 'light');
    if (root.getAttribute('data-bs-theme') !== m) root.setAttribute('data-bs-theme', m);
  }
  apply();
  if (mq.addEventListener) mq.addEventListener('change', apply);
  new MutationObserver(apply).observe(root, { attributes: true, attributeFilter: ['data-theme'] });
})();
