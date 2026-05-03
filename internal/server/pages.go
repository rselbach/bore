package server

import (
	"html/template"
	"net/http"
)

var homeTemplate = template.Must(template.New("home").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>bore</title>
  <style>
    :root { color-scheme: light dark; font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: Canvas; color: CanvasText; }
    main { width: min(560px, calc(100vw - 32px)); }
    h1 { font-size: 44px; line-height: 1; margin: 0 0 12px; letter-spacing: 0; }
    p { font-size: 17px; line-height: 1.5; margin: 0 0 24px; color: color-mix(in srgb, CanvasText 72%, transparent); }
    a { color: LinkText; }
    code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
  </style>
</head>
<body>
  <main>
    <h1>bore</h1>
    <p>Private preview for exposing local HTTP services through transient public tunnels.</p>
    <p><a href="/device">Authorize a CLI device</a></p>
  </main>
</body>
</html>`))

var deviceTemplate = template.Must(template.New("device").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Authorize device</title>
  <style>
    :root { color-scheme: light dark; font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: Canvas; color: CanvasText; }
    main { width: min(420px, calc(100vw - 32px)); }
    h1 { font-size: 32px; line-height: 1.1; margin: 0 0 16px; letter-spacing: 0; }
    label { display: block; font-size: 14px; margin-bottom: 8px; }
    input { box-sizing: border-box; width: 100%; font: inherit; font-size: 24px; letter-spacing: 0; text-transform: uppercase; padding: 12px; border: 1px solid color-mix(in srgb, CanvasText 25%, transparent); border-radius: 8px; background: Canvas; color: CanvasText; }
    button { margin-top: 12px; width: 100%; font: inherit; font-weight: 700; padding: 12px 14px; border: 0; border-radius: 8px; color: Canvas; background: CanvasText; cursor: pointer; }
    p { line-height: 1.5; color: color-mix(in srgb, CanvasText 72%, transparent); }
    .error { color: #b42318; }
  </style>
</head>
<body>
  <main>
    <h1>Authorize device</h1>
    {{if .Error}}<p class="error">{{.Error}}</p>{{else}}<p>Enter the code shown by the CLI.</p>{{end}}
    <form method="post" action="/device">
      <label for="user_code">Device code</label>
      <input id="user_code" name="user_code" autocomplete="one-time-code" autofocus required placeholder="ABCD-EFGH">
      <button type="submit">Continue with GitHub</button>
    </form>
  </main>
</body>
</html>`))

var doneTemplate = template.Must(template.New("done").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Device authorized</title>
  <style>
    :root { color-scheme: light dark; font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: Canvas; color: CanvasText; }
    main { width: min(460px, calc(100vw - 32px)); }
    h1 { font-size: 32px; line-height: 1.1; margin: 0 0 12px; letter-spacing: 0; }
    p { line-height: 1.5; color: color-mix(in srgb, CanvasText 72%, transparent); }
  </style>
</head>
<body>
  <main>
    <h1>Device authorized</h1>
    <p>You can return to the CLI now.</p>
  </main>
</body>
</html>`))

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = homeTemplate.Execute(w, nil)
}

func (s *Server) handleDevicePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = deviceTemplate.Execute(w, nil)
}

func (s *Server) renderDeviceError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	_ = deviceTemplate.Execute(w, map[string]string{"Error": message})
}
