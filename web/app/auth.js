// auth.js: when the pages ask for their password again, as once it was changed or reset, a page
// that asks for something reloads, and so shows the login page, which asks for it.
(function () {
  var f = window.fetch;
  if (!f || f.rotaAuth) return;
  window.fetch = function () {
    return f.apply(this, arguments).then(function (r) {
      if (r.status === 401 && r.headers.get('X-Rota-Login')) location.reload();
      return r;
    });
  };
  window.fetch.rotaAuth = true;
})();
