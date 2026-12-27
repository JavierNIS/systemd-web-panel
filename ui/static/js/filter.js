// Filters table rows in the browser, without asking the server again: the
// whole table is already in the page, so this only hides and shows rows.
// Each [data-filter-input] names the id of the <tbody> it filters.

(function () {
  document.querySelectorAll("[data-filter-input]").forEach(function (input) {
    var targetId = input.getAttribute("data-filter-input");
    var body = document.getElementById(targetId);
    if (!body) {
      return;
    }
    var rows = body.querySelectorAll("tr");

    input.addEventListener("input", function () {
      var term = input.value.trim().toLowerCase();
      rows.forEach(function (row) {
        var text = row.textContent.toLowerCase();
        row.style.display = text.includes(term) ? "" : "none";
      });
    });
  });
})();
