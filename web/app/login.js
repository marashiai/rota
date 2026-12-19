// login.js: the login page. A key this device kept opens the pages without asking; otherwise the
// human types the password, or chooses one while the pages have none. A device that remembers
// keeps the key in localStorage, so it does not ask again when its cookie is gone.
(function () {
  var KEY = 'rota.login', TRIED = 'rota.login.tried';
  var f = document.getElementById('f'), pw = document.getElementById('pw'), again = document.getElementById('again');
  var keep = document.getElementById('keep'), msg = document.getElementById('msg'), first = f.dataset.first === 'true';
  function store(k, v) { try { v === null ? localStorage.removeItem(k) : localStorage.setItem(k, v); } catch (e) {} }
  function kept() { try { return localStorage.getItem(KEY); } catch (e) { return null; } }
  function show(text) { f.hidden = false; msg.textContent = text || ''; pw.focus(); }
  function send(body) {
    return fetch('/login', {method: 'POST', body: new URLSearchParams(body), cache: 'no-store'})
      .then(function (r) { return r.json().catch(function () { return {error: r.statusText}; }).then(function (j) { j.ok = r.ok; return j; }); });
  }
  function opened() { // the page asked for, now with the cookie
    try { sessionStorage.setItem(TRIED, String(Date.now())); } catch (e) {}
    location.reload();
  }
  var tried = 0;
  try { tried = Number(sessionStorage.getItem(TRIED)) || 0; sessionStorage.removeItem(TRIED); } catch (e) {}
  if (Date.now() - tried < 15000) { // back here just after logging in: the browser did not keep the cookie
    show('This browser did not keep the login: allow cookies for this site, then type the password.');
  } else if (first) {
    store(KEY, null); // a key from before a reset opens nothing
    show('');
  } else if (kept()) {
    send({key: kept(), keep: '1'}).then(function (j) {
      if (j.ok) return opened();
      store(KEY, null);
      show(j.error);
    }, function () { show('The pages did not answer: try again.'); });
  } else {
    show('');
  }
  f.addEventListener('submit', function (e) {
    e.preventDefault();
    if (first && pw.value !== again.value) { msg.textContent = 'The two are not the same: type them again.'; again.value = ''; again.focus(); return; }
    var body = first ? {'new': pw.value} : {password: pw.value};
    if (keep.checked) body.keep = '1';
    msg.textContent = '';
    f.querySelector('button').disabled = true;
    send(body).then(function (j) {
      f.querySelector('button').disabled = false;
      if (!j.ok) { msg.textContent = j.error || 'That did not work'; pw.select(); return; }
      store(KEY, keep.checked ? j.key : null);
      opened();
    }, function () { f.querySelector('button').disabled = false; msg.textContent = 'The pages did not answer: try again.'; });
  });
})();
