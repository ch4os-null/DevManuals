(function () {
  var header = document.getElementById("site-header");
  if (!header || header.getAttribute("data-transparent-top") !== "true") {
    return;
  }

  var scrolledClasses = ["bg-[#0D1B2A]/95", "backdrop-blur-md", "shadow-md", "border-white/10"];

  function updateHeader() {
    if (window.scrollY > 40) {
      header.classList.remove("bg-transparent");
      for (var i = 0; i < scrolledClasses.length; i++) {
        header.classList.add(scrolledClasses[i]);
      }
    } else {
      for (var j = 0; j < scrolledClasses.length; j++) {
        if (scrolledClasses[j] !== "border-white/10") {
          header.classList.remove(scrolledClasses[j]);
        }
      }
      header.classList.add("bg-transparent");
    }
  }

  updateHeader();
  window.addEventListener("scroll", updateHeader, { passive: true });
})();
