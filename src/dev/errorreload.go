package dev

import (
	"encoding/json"
	"net/http"

	"github.com/lynjsx/lyn-go/lyn"
)

// errorReloadJS reloads an error page once the code changes: the page isn't rendered by the app, so the hot
// reload module isn't on it. CHECK is true for build errors: the fix may have come between this page and its
// stream, so the first message asks whether the page works by now. A runtime panic's page doesn't ask, because
// that would run the handler again. While the server is stopped the waits grow to 10 seconds.
const errorReloadJS = `(function () {
  if (typeof EventSource !== 'function') return;
  var last, source, timer, wait = 1000;
  function open() {
    clearTimeout(timer);
    source = new EventSource(URL_);
    source.onmessage = function (event) {
      wait = 1000;
      var code = JSON.parse(event.data).code;
      if (last !== undefined && code !== last) return location.reload();
      if (last === undefined && CHECK) {
        fetch(location.href, { headers: { Accept: 'text/html' }, cache: 'no-store' }).then(function (res) {
          if (res.status < 500) location.reload();
        }, function () {});
      }
      last = code;
    };
    source.onerror = function () {
      if (source.readyState === 2) return; // no dev server behind this page
      source.close();
      source = null;
      timer = setTimeout(retry, wait);
      wait = Math.min(wait * 2, 10000);
    };
  }
  function retry() { if (!source && !document.hidden) open(); }
  addEventListener('focus', retry);
  document.addEventListener('visibilitychange', retry);
  open();
})();`

// errorReloadScript is the script tag for an error page. Only a GET is reloaded: a form would be sent again.
func errorReloadScript(r *http.Request, check bool) string {
	if r.Method != http.MethodGet {
		return ""
	}
	url, _ := json.Marshal(lyn.URL("/_lyn/hmr")) // escapes <, > and &
	on, _ := json.Marshal(check)
	return "<script>(function(URL_, CHECK){" + errorReloadJS + "})(" + string(url) + ", " + string(on) + ")</script>"
}
