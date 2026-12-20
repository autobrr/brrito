const root = document.documentElement;
const theme = document.querySelector("#theme");
const menu = document.querySelector("#menu");
const navigation = document.querySelector("#navigation");

function setNight(night) {
  root.classList.toggle("night", night);
  theme.setAttribute("aria-pressed", String(night));
  document.querySelector('meta[name="theme-color"]').content = night ? "#171729" : "#fff7e7";
}

try {
  setNight(localStorage.getItem("brrito-theme") === "night");
} catch {
  setNight(false);
}

theme.addEventListener("click", () => {
  const night = !root.classList.contains("night");
  setNight(night);
  try {
    localStorage.setItem("brrito-theme", night ? "night" : "day");
  } catch {}
});

function setMenu(open) {
  menu.setAttribute("aria-expanded", String(open));
  navigation.classList.toggle("open", open);
}

menu.addEventListener("click", event => {
  const open = !navigation.classList.contains("open");
  setMenu(open);
  if (open && event.detail === 0) navigation.querySelector("a").focus();
});
document.addEventListener("click", event => {
  if (!menu.contains(event.target)) setMenu(false);
});
document.addEventListener("focusin", event => {
  if (!navigation.contains(event.target) && event.target !== menu) setMenu(false);
});
document.addEventListener("keydown", event => {
  if (event.key === "Escape" && navigation.classList.contains("open")) {
    setMenu(false);
    menu.focus();
  }
});

const feedback = document.querySelector(".feedback");
let copiedButton;
let dismiss;

function clearCopy(button) {
  if (button !== copiedButton) return;
  clearTimeout(dismiss);
  button.querySelector("use").setAttribute("href", "#copy");
  button.classList.remove("copied");
  feedback.textContent = "";
  copiedButton = null;
}

const app = document.querySelector("#app");
const action = document.querySelector("#action");
const command = document.querySelector("#command");
const recipes = document.querySelectorAll("[data-recipe]");
const info = document.querySelector(".app-info");
const hint = document.querySelector("#hint");
const instructions = {
  install: hint.textContent,
  status: "Show the installed app and check whether it’s running.",
  logs: "Read the last 100 log lines from the service.",
  upgrade: "Preview the upgrade within the version limit set for this app.",
  repair: "Restore files, services, or settings flagged by brrito doctor. This can restart the app.",
};

function showCommand() {
  const recipe = recipes[app.selectedIndex];
  const upgrade = action.querySelector('[value="upgrade"]');
  upgrade.disabled = app.value === "nginx";
  if (upgrade.disabled && action.value === "upgrade") action.value = "install";
  const preview = action.value === "install" || action.value === "upgrade";
  const icon = recipe.querySelector("svg").cloneNode(true);
  info.querySelector("svg")?.remove();
  info.prepend(icon);
  document.querySelector("#app-title").textContent = app.selectedOptions[0].text;
  document.querySelector("#description").textContent = recipe.dataset.description;
  command.querySelector(".verb").textContent = action.value;
  command.querySelector(".name").textContent = app.value;
  command.querySelector(".flag").textContent = preview ? "--dry-run" : "";
  const proxy = app.value === "nginx" || app.value === "caddy";
  hint.textContent = proxy && action.value === "install"
    ? "Preview the proxy setup. Without a domain, the proxy serves plain HTTP."
    : instructions[action.value];
  clearCopy(command.nextElementSibling);
}

for (const link of recipes) {
  app.add(new Option(link.textContent.trim(), link.dataset.recipe));
  link.addEventListener("click", () => {
    app.value = link.dataset.recipe;
    action.value = "install";
    showCommand();
  });
}
app.addEventListener("change", showCommand);
action.addEventListener("change", showCommand);
document.querySelector(".choices").hidden = false;
showCommand();

for (const button of document.querySelectorAll(".snippet button")) {
  button.addEventListener("click", async () => {
    if (copiedButton) clearCopy(copiedButton);
    const snippet = button.previousElementSibling;
    const text = snippet.textContent.trimEnd();
    try {
      await navigator.clipboard.writeText(text);
      if (text !== snippet.textContent.trimEnd()) return;
      button.querySelector("use").setAttribute("href", "#check");
      button.classList.add("copied");
      feedback.textContent = "Copied to clipboard";
    } catch {
      if (text !== snippet.textContent.trimEnd()) return;
      window.getSelection().selectAllChildren(snippet);
      feedback.textContent = "Copy unavailable. Use Copy on the highlighted text.";
    }
    copiedButton = button;
    dismiss = setTimeout(() => clearCopy(button), 2200);
  });
}
