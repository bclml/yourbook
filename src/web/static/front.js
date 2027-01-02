"use strict";
// Everyone's extension on the box, and what callers from outside get first: a
// menu, or an assistant.
const weekdays = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const clockOf = (minutes) => `${String(Math.floor(minutes / 60) % 24).padStart(2, "0")}:${String(minutes % 60).padStart(2, "0")}`;
const minutesOf = (clock) => { const [h, m] = clock.split(":").map(Number); return h * 60 + m; };
let menuKeys = [];

function drawExtensions(n) {
  const others = n.people.filter((p) => p.extension !== n.own);
  $("#phone-home").hidden = !others.length;
  $("#phone-own").textContent = `Your extension is ${n.own}. Calls between people here are free.`;
  $("#phone-people").replaceChildren(...others.map((p) => {
    const go = el("button", { type: "button", textContent: "Call", disabled: !p.here });
    go.onclick = () => attempt(go, () => dialNumber(p.extension));
    return el("li", {}, face(p.id, p.name), el("div", { className: "grow" }, el("b", { textContent: p.name }), " ", el("span", { className: "small", textContent: p.here ? p.extension : `${p.extension}, not signed in on the box` })), go);
  }));
  $("#phone-front").hidden = !n.account.on;
  const form = $("#phone-menu");
  if (form.contains(document.activeElement)) return;
  const m = n.menu, f = form.elements;
  f.way.value = m.way;
  f.hello.value = m.hello;
  f.hours.checked = m.hours;
  f.from.value = clockOf(m.from);
  f.until.value = clockOf(m.until);
  f.closed.value = m.closed ?? "";
  $("#menu-days").replaceChildren(...weekdays.map((name, i) => el("label", {}, el("input", { type: "checkbox", name: "day", value: i, checked: m.days.includes(i) }), name)));
  menuKeys = m.keys.map((k) => ({ ...k, to: k.to ?? [] }));
  drawMenu();
}

// drawMenu shows the keys. What a key does decides what else is asked for.
function drawMenu() {
  const way = $("#phone-menu").elements.way.value;
  $("#callers-more").hidden = !way;
  $("#menu-keys-box").hidden = way !== "menu";
  $("#menu-hours").hidden = !$("#phone-menu").elements.hours.checked;
  $("#menu-note").textContent = way === "assistant" ? "It asks who is calling and why. Then it rings the right person, who sees the answer before picking up, or it takes a message. What callers say is turned into text on your own box." : "Callers can also enter an extension at any time.";
  $("#menu-keys").replaceChildren(...menuKeys.map((k, i) => {
    const change = (name, input) => { input.onchange = () => { k[name] = input.value; if (name === "do") drawMenu(); }; return input; };
    const key = change("key", el("select", { ariaLabel: "Key" }, ...[..."1234567890"].map((d) => el("option", { value: d, textContent: d }))));
    key.value = k.key;
    const what = change("do", el("select", { ariaLabel: `What key ${k.key} does` }, ...[["ring", "rings"], ["message", "takes a message"], ["say", "says something"]].map(([value, textContent]) => el("option", { value, textContent }))));
    what.value = k.do;
    const parts = [key, what];
    if (k.do !== "message") parts.push(change("say", el("input", { value: k.say, maxLength: 200, placeholder: k.do === "ring" ? "Name, such as the office" : "Opening hours: we are open from nine to five", ariaLabel: "What it is for" })));
    if (k.do === "ring") parts.push(el("span", { className: "choices" }, ...lineNow.people.map((p) => {
      const tick = el("input", { type: "checkbox", checked: k.to.includes(p.id) });
      tick.onchange = () => { k.to = tick.checked ? [...k.to, p.id] : k.to.filter((id) => id !== p.id); };
      return el("label", {}, tick, p.name);
    })));
    const drop = el("button", { type: "button", className: "quiet", textContent: "Remove" });
    drop.onclick = () => { menuKeys.splice(i, 1); drawMenu(); };
    return el("li", { className: "menu-key" }, ...parts, drop);
  }));
  $("#menu-add").hidden = menuKeys.length >= 10;
}
$("#phone-menu").addEventListener("change", (event) => { if (["way", "hours"].includes(event.target.name)) drawMenu(); });
$("#menu-add").onclick = () => { menuKeys.push({ key: [..."1234567890"].find((d) => !menuKeys.some((k) => k.key === d)), do: "ring", to: [], say: "" }); drawMenu(); };
onSubmit("#phone-menu", async (form, v) => {
  await call("phone-menu", { way: v.way, hello: v.hello, closed: v.closed, hours: form.elements.hours.checked, from: minutesOf(v.from || "09:00"), until: minutesOf(v.until || "17:00"), days: [...document.querySelectorAll("#menu-days input:checked")].map((d) => Number(d.value)), keys: menuKeys });
  document.activeElement?.blur();
  await loadPhone();
  notice("Callers get this from now on.");
});

// drawThrough offers everyone else on the box, while in a call.
function drawThrough(c) {
  const select = $("#line-through"), people = (lineNow?.people ?? []).filter((p) => p.here && p.extension !== lineNow.own && p.extension !== c.number);
  select.hidden = c.state !== "talking" || !lineSound || !people.length;
  if (select === document.activeElement) return;
  select.replaceChildren(el("option", { value: "", textContent: "Put through to…" }), ...people.map((p) => el("option", { value: p.id, textContent: p.name })));
}
$("#line-through").onchange = (event) => attempt(null, async () => {
  const number = event.target.value;
  event.target.blur();
  if (number) await call("phone-through", { id: page.line.id, number });
  await refresh();
});

// A language model at home, in the Hardware room. One button does whatever is
// needed next: get Ollama, get a model, or connect.
let thinkNow, thinkSoon;
const thinkSteps = { program: "Getting Ollama, the free program that it needs", unpack: "Unpacking Ollama. This can take a few minutes", model: "Getting the model" };
async function loadThink() {
  const t = thinkNow = await call("think", {}).catch(() => null), form = $("#think-form").elements;
  $("#think-setup").hidden = !t;
  if (!t) return;
  const why = "Ask then understands whole sentences and answers questions, and the phone's assistant understands callers better. Nothing you say leaves your home.";
  let now, next = null;
  if (t.get.step) now = `${thinkSteps[t.get.step]}. You can close this page meanwhile.`;
  else if (t.on) {
    now = t.models.length ? `Connected, with ${t.model}. Ask and the phone's assistant use it.` : "It doesn't answer at the moment. Ask and the phone's assistant work more simply without it.";
    if (t.newer) next = ["Get the newer Ollama", "think-setup"];
  } else if (t.models.length) [now, next] = [`It is ready on ${t.here ? "this box" : "your other computer"}. ${why}`, ["Use it", "think-set", { on: true, own: t.own ?? false, address: t.address, model: t.model || t.models[0] }]];
  else if (t.empty) [now, next] = [`Ollama is there, and only needs a model. ${why}`, ["Get a model, about 2 GB", "think-get"]];
  else if (t.plan.can && !t.plan.room) [now, next] = [why, [`Set it up, about ${Math.max(1, Math.round(t.plan.gb))} GB to download`, "think-setup"]];
  else now = t.plan.can ? `${why} This box needs about ${t.plan.room} GB more free room for it.` : `${why} This box can't run one, but another computer at home can. Install the free program Ollama there, and enter its address below.`;
  $("#think-now").textContent = now;
  if (t.get.problem) $("#think-now").append(" ", t.get.problem[0].toUpperCase() + t.get.problem.slice(1) + ".");
  $("#think-part").hidden = !t.get.step;
  if (t.get.step === "unpack") $("#think-part").removeAttribute("value"); else $("#think-part").value = t.get.part;
  const go = $("#think-go");
  go.hidden = !next;
  if (next) {
    go.textContent = next[0];
    go.onclick = () => attempt(go, async () => { await call(next[1], next[2] ?? {}); await loadThink(); });
  }
  clearTimeout(thinkSoon);
  if (t.get.step && roomNow() === "gear") thinkSoon = setTimeout(() => loadThink().catch(() => {}), 2000);
  $("#think-where").hidden = Boolean(t.get.step);
  $("#think-remove").hidden = !t.own || Boolean(t.get.step);
  form.address.value = t.address;
  form.model.replaceChildren(...t.models.map((m) => el("option", { value: m, textContent: m })));
  if (t.model) form.model.value = t.model;
  $("#think-models").hidden = !t.models.length;
  $("#think-off").hidden = !t.on;
  $("#lend").hidden = !t.on;
  if (t.on) showLent(await call("think-lent", {}));
}
// Home Assistant may use the model as well. The key comes only when it is made.
function showLent(l) {
  $("#lend-on").hidden = l.on;
  $("#lend-how").hidden = !l.on;
  $("#lend-address").value = l.address;
  $("#lend-key").value = l.key ?? "";
  $("#lend-key-row").hidden = !l.key;
  $("#lend-lost").hidden = Boolean(l.key);
}
for (const [id, on] of [["lend-on", true], ["lend-new", true], ["lend-off", false]]) $("#" + id).onclick = (event) => attempt(event.target, async () => showLent(await call("think-lend", { on })));
for (const id of ["lend-address", "lend-key"]) $("#" + id).onclick = async (event) => { event.target.select(); if (await copyText(event.target.value)) notice("Copied."); };
onSubmit("#think-form", async (form, v) => { await call("think-set", { on: true, address: v.address, model: v.model ?? "", own: Boolean(thinkNow.own) && v.address === thinkNow.address }); await loadThink(); });
$("#think-off").onclick = (event) => attempt(event.target, async () => { await call("think-set", { on: false, address: thinkNow.address, model: thinkNow.model, own: thinkNow.own ?? false }); await loadThink(); });
$("#think-remove").onclick = (event) => attempt(event.target, async () => {
  if (!confirm("Remove the language model and Ollama from this box? You can set them up again, but they have to be downloaded again.")) return;
  await call("think-remove", {});
  await loadThink();
});
