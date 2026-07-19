// Filtra filas de tabla en el cliente sin llamadas al servidor.
// El servidor ya mandó toda la tabla renderizada; esto solo esconde/muestra filas.
// Reusable: busca por [data-filter-target] y filtra filas dentro de él.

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
