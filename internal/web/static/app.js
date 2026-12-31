// The pages work without this. It looks again while something loads, asks
// before something goes to GitHub, and makes the app installable.
let edited = false;
let timer;

const main = () => document.querySelector("main");

async function reload() {
  if (edited || document.hidden || !main() || main().hasAttribute("data-keep")) return;
  try {
    const res = await fetch(location.href, { headers: { Accept: "text/html" } });
    if (res.redirected && new URL(res.url).pathname === "/login") return location.assign("/login");
    const next = new DOMParser().parseFromString(await res.text(), "text/html").querySelector("main");
    if (next && !edited && !document.querySelector("details.more[open]")) main().replaceWith(document.adoptNode(next));
  } catch {
    // Offline: the next look may work.
  }
  look();
}

function look() {
  clearTimeout(timer);
  if (main()?.hasAttribute("data-poll")) timer = setTimeout(reload, 2500);
}

document.addEventListener("input", () => { edited = true; });
document.addEventListener("visibilitychange", () => { if (!document.hidden) reload(); });

document.addEventListener("submit", (e) => {
  const form = e.target;
  let question = form.dataset.confirm;
  if (form.dataset.submit) {
    const [, , owner, name, n] = form.dataset.submit.split("/");
    const picked = form.querySelectorAll("input[type=checkbox]:checked").length;
    const does = form.querySelector("input[name=event]:checked").dataset.does;
    question = `${does} ${owner}/${name}#${n} with ${picked} comment${picked === 1 ? "" : "s"}?`;
  }
  if (question && !confirm(question)) return e.preventDefault();
  // After the browser has read the form: a disabled button isn't sent.
  setTimeout(() => form.querySelectorAll("button").forEach((b) => { b.disabled = true; }));
});

// Back from the phone's page cache: the buttons work again.
addEventListener("pageshow", (e) => { if (e.persisted) location.reload(); });

// "Back" goes to the tab you came from.
if (main()?.dataset.tab) sessionStorage.setItem("tab", main().dataset.tab);
else document.querySelector('.back[href="/"]')?.setAttribute("href", sessionStorage.getItem("tab") || "/");

// The QR code's link carries the login code behind the #.
const code = document.querySelector("#code");
if (code && location.hash.length > 1) {
  code.value = decodeURIComponent(location.hash.slice(1));
  history.replaceState(null, "", "/login");
  code.form.requestSubmit();
}

navigator.serviceWorker?.register("/sw.js");
look();
