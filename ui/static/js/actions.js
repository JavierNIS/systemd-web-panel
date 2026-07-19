// Wires up service action buttons (start/stop/reload). A click sends a
// POST and drops the server's response fragment into a new row right below
// the one that was clicked - no page reload, one listener via delegation
// so it also covers rows added or re-rendered later.

(function () {
  document.addEventListener("click", function (event) {
    var button = event.target.closest("[data-service-action]");
    if (!button) {
      return;
    }

    var action = button.getAttribute("data-service-action");
    var name = button.getAttribute("data-service-name");
    var row = button.closest("tr");

    button.disabled = true;

    // Trailing slash matters: the route is registered as
    // "POST /services/{name}/<action>/{$}", an exact-match pattern that
    // only matches WITH the trailing slash. Calling it without one would
    // hit ServeMux's redirect-to-canonical-slash behaviour, and a redirect
    // on a POST can silently turn into a GET on the retry - safer to just
    // call the exact registered path.
    var url = "/services/" + encodeURIComponent(name) + "/" + action + "/";

    fetch(url, { method: "POST" })
      .then(function (response) {
        return response.text();
      })
      .then(function (html) {
        showResult(row, html);
      })
      .catch(function () {
        showResult(row, '<div class="action-result action-error">Network error.</div>');
      })
      .finally(function () {
        button.disabled = false;
      });
  });

  function showResult(row, html) {
    var next = row.nextElementSibling;
    if (next && next.classList.contains("action-result-row")) {
      next.remove();
    }

    var resultRow = document.createElement("tr");
    resultRow.className = "action-result-row";
    resultRow.innerHTML = '<td colspan="' + row.children.length + '">' + html + "</td>";
    row.after(resultRow);
  }
})();
