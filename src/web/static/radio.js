"use strict";
// The MeshCore room: text messages over a MeshCore radio. They travel from radio
// to radio, without internet. Everyone has their own nickname.
//
// The box's radio comes first. Away from home a phone reaches it through the
// private network, like everything else on the box. A phone can also have a radio
// of its own over Bluetooth, for when the box can't be reached. Those messages
// stay on the phone, see src/web/pocket.go.
let air = null, openAir = "", airTimer, airOwn = false, airWish = "";
const airCall = (name, body) => call(`${airOwn ? "pocket" : "radio"}-${name}`, airOwn ? { ...body, person: page.person ?? "" } : body);
const airBytes = (text) => new TextEncoder().encode(text).length;
const airStates = { waiting: "Waiting for its turn", sent: "Sent", delivered: "Delivered", lost: "No answer" };

async function loadRadio() {
  clearTimeout(airTimer);
  const own = ownRadio ? await call("pocket", { person: page.person ?? "" }) : null, both = Boolean(own?.radio.port && page.radio);
  const before = airOwn;
  airOwn = Boolean(own?.radio.port) && (!page.radio || airWish === "own");
  if (before !== airOwn) openAir = $("#radio-rename input").value = "";
  air = airOwn ? own : page.ready ? await call("radio", {}) : own;
  $("#radio-which").hidden = !both;
  $("#radio-home").setAttribute("aria-pressed", String(!airOwn));
  $("#radio-own").setAttribute("aria-pressed", String(airOwn));
  $("#radio-pick").hidden = !ownRadio || Boolean(own.radio.port);
  $("#radio-pick").className = page.radio ? "quiet" : "go";
  $("#radio-forget").hidden = !airOwn;
  // A phone without any radio yet sees how to get one, and not an empty chat.
  const none = ownRadio && !own.radio.port && !page.radio;
  $("#radio-none").hidden = !none;
  drawRadio();
  if (none && !air.name) $("#radio-state").textContent = "", $("#radio-start").hidden = true;
  if (roomNow() === "radio" && air.new && !document.hidden) await airCall("seen", {});
  if (roomNow() === "radio") airTimer = setTimeout(() => loadRadio().catch(() => {}), 2500);
}

function drawRadio() {
  const r = air.radio, named = Boolean(air.name);
  $("#radio-state").textContent = !r.port ? "No radio is connected to the box. People at home can still write to each other here."
    : !r.on ? r.problem ? `${r.problem[0].toUpperCase()}${r.problem.slice(1)}.` : "Connecting to the radio…"
    : r.resting ? "The radio used its share of the air for this hour. Your messages go out a little later."
    : named ? `You are on the air as ${air.name}${airOwn ? ", over this phone's radio" : page.remote ? ", over the radio at home" : ""}.` : "The radio is ready.";
  $("#radio-state").className = r.port && !r.on && r.problem ? "bad" : "small";
  $("#radio-start").hidden = named;
  if (!named && !$("#radio-start input").value && document.activeElement !== $("#radio-start input")) $("#radio-start input").value = (page.status?.name ?? "").split(" ")[0];
  $("#radio-talk").hidden = !named;
  if (!named) return;
  const nick = $("#radio-rename input");
  if (document.activeElement !== nick && (!nick.value || nick.value === nick.dataset.was)) nick.value = air.name; // and not over what someone types
  nick.dataset.was = air.name;
  const chat = air.chats.find((c) => c.id === openAir) ?? air.chats[0];
  openAir = chat?.id ?? "";
  const focused = document.activeElement?.closest("#radio-chats button")?.dataset.id;
  $("#radio-chats").replaceChildren(...air.chats.map((c) => {
    const button = el("button", { type: "button" }, c.open ? el("span", { className: "tile" }, icon("channel")) : face(c.id, c.name), el("span", { textContent: c.name }));
    button.dataset.id = c.id;
    button.setAttribute("aria-pressed", String(c.id === openAir));
    if (c.new && c.id !== openAir) button.append(el("span", { className: "count", textContent: c.new, title: `${c.new} new` }));
    button.onclick = () => { openAir = c.id; drawRadio(); $("#radio-lines").scrollTop = 1e9; };
    return el("li", {}, button);
  }));
  if (focused) [...document.querySelectorAll("#radio-chats button")].find((b) => b.dataset.id === focused)?.focus();
  $("#radio-nobody").hidden = air.chats.some((c) => !c.open);
  $("#radio-chat").hidden = !chat;
  if (!chat) return;
  $("#radio-title").textContent = chat.name;
  $("#radio-about").textContent = chat.open ? "Anyone nearby with a MeshCore radio can read this and write here." : chat.home ? "At home, on this box." : chat.blocked ? "You blocked them." : `On the radio. Last heard ${new Date(chat.heard).toLocaleString([], { dateStyle: "medium", timeStyle: "short" })}. Only the two of you can read this.`;
  const list = $("#radio-lines"), atEnd = list.scrollHeight - list.scrollTop - list.clientHeight < 60;
  list.replaceChildren(...air.lines.filter((l) => l.chat === chat.id).map((l) => el("li", { className: l.mine ? "mine" : "" }, face(l.mine ? page.me ?? "me" : chat.open ? l.from || "?" : chat.id, l.mine ? air.name : l.from || "?"),
    el("div", {}, el("span", { className: "name", textContent: l.mine ? "You" : l.from || "Someone" }), " ", when(l.at), el("p", { className: "text", textContent: l.text }),
      l.mine ? el("span", { className: l.state === "lost" ? "small bad" : "small", textContent: airStates[l.state] ?? "" }) : ""))));
  if (atEnd) list.scrollTop = list.scrollHeight;
  $("#radio-say").hidden = chat.blocked;
  airRoom();
  const extra = [];
  if (!chat.open && !chat.home) {
    const block = el("button", { type: "button", className: "quiet", textContent: chat.blocked ? "Unblock" : "Block" });
    block.onclick = () => attempt(block, async () => { await airCall("block", { chat: chat.id, on: !chat.blocked }); await loadRadio(); });
    extra.push(block);
  }
  if (chat.id !== "Public" && !chat.home) {
    const drop = el("button", { type: "button", className: "quiet danger", textContent: chat.open ? "Leave this channel" : "Remove" });
    drop.onclick = () => { if (confirm(`Remove ${chat.name} and what was said there?`)) attempt(drop, async () => { await airCall("drop", { chat: chat.id }); openAir = ""; await loadRadio(); }); };
    extra.push(drop);
  }
  $("#radio-chat-more").replaceChildren(...extra);
}

// airRoom tells how much still fits. Radio messages are short.
function airRoom() {
  const chat = air?.chats.find((c) => c.id === openAir), left = (air?.max ?? 0) - (chat?.open ? airBytes(air.name) + 2 : 0) - airBytes($("#radio-say textarea").value.trim());
  $("#radio-left").textContent = left < 0 ? `${-left} too long` : left < 40 ? `${left} left` : "";
  $("#radio-left").className = left < 0 ? "small bad" : "small";
}
$("#radio-say textarea").oninput = airRoom;
onSubmit("#radio-start", async (form, { name }) => { await airCall("name", { name }); await loadRadio(); });
onSubmit("#radio-rename", async (form, { name }) => { await airCall("name", { name }); $("input", form).value = ""; $("input", form).blur(); await loadRadio(); notice(`Radios nearby now see you as ${air.name}.`); });
onSubmit("#radio-join", async (form, { name, key }) => { await airCall("join", { name, key }); openAir = key ? name.trim() : name.trim().toLowerCase(); form.reset(); await loadRadio(); });
onSubmit("#radio-say", async (form, { body }) => { await airCall("say", { chat: openAir, body }); form.reset(); await loadRadio(); $("#radio-lines").scrollTop = 1e9; });
$("#radio-hello").onclick = (event) => attempt(event.target, async () => { await airCall("hello", {}); notice(air.radio.on ? "Advert sent. Radios nearby now learn who you are." : "Your advert goes out once the radio is connected."); });

for (const [id, wish] of [["#radio-home", ""], ["#radio-own", "own"]]) $(id).onclick = (event) => attempt(event.target, async () => { airWish = wish; await loadRadio(); });

// The app shows Android's own list of radios nearby. First the box says whether
// this person may have one.
$("#radio-pick").onclick = (event) => attempt(event.target, async () => { await call("pocket-use", { on: true }); inApp.radioPick(); });
// The app calls this once the person chose a radio, or didn't.
function yourbookRadio(chosen) {
  attempt(null, async () => {
    if (chosen) airWish = "own"; else await call("pocket-use", { on: false });
    if (roomNow() === "radio") await loadRadio();
  });
}
$("#radio-forget").onclick = (event) => attempt(event.target, async () => { await call("pocket-use", { on: false }); inApp.radioForget(); await loadRadio(); });
// While the box is away there is no room to go to, so the chat comes here.
$("#away-radio").onclick = (event) => attempt(event.target, async () => {
  location.hash = "radio";
  $("#away").append($("#radio"));
  $("#radio").hidden = false;
  await loadRadio();
  $("#away-radio").hidden = true;
});

// Connecting the box's radio, for whoever runs the box. This also draws the
// HopCell room, as the box tells of both at once.
async function loadRadioSetup() {
  const s = await call("radio-setup", {}).catch(() => null);
  $("#radio-setup").hidden = $("#link-setup").hidden = !s;
  if (!s) return;
  // Without a radio this comes first in the room, and afterwards last.
  const setup = $("#radio-setup"), next = s.radio.port ? null : $("#radio-state");
  if (setup.nextElementSibling !== next) $("#radio").insertBefore(setup, next);
  const r = s.radio, where = $("#radio-region");
  const use = async (port, region = where.value) => { await call("radio-use", { port, region }); setTimeout(() => loadRadioSetup().catch(() => {}), 2500); await refresh(); await loadRadioSetup(); };
  if (!where.options.length) where.append(el("option", { value: "", textContent: "Choose" }), ...s.regions.map((g) => el("option", { value: g.id, textContent: g.name })));
  if (document.activeElement !== where) where.value = r.region ?? "";
  where.onchange = () => { if (r.port) attempt(where, () => use(r.port)); };
  const needs = r.modem || /where you live/.test(r.problem ?? "");
  $("#radio-region-box").hidden = !needs;
  $("#radio-now").textContent = !r.port ? "Plug a MeshCore or HopCell radio into the box, and everyone here can text with radios nearby, without internet." : r.on ? `${r.name || "Your radio"} works${r.mhz ? `, on ${r.mhz} MHz` : ""}. ${r.heard ? `Last heard something ${new Date(r.heard).toLocaleTimeString([], { timeStyle: "short" })}.` : "Nothing heard yet."}` : r.problem ? `${r.problem[0].toUpperCase()}${r.problem.slice(1)}.` : "Connecting…";
  $("#radio-ports").replaceChildren(...(r.port ? [] : s.ports).map((p) => {
    const go = el("button", { type: "button", textContent: "This is my radio" });
    go.onclick = () => attempt(go, () => use(p.id));
    return el("li", {}, el("span", { className: "grow", textContent: p.name }), go);
  }));
  const stop = $("#radio-stop");
  stop.hidden = !r.port;
  stop.onclick = () => attempt(stop, () => use(""));
  $("#radio-wifi").hidden = Boolean(r.port);
  drawLink(s.link);
  clearTimeout(radioAgain); // or each look would start a round of its own
  const here = () => ["hopcell", "radio"].includes(roomNow());
  if (here()) radioAgain = setTimeout(() => { if (here()) loadRadioSetup().catch(() => {}); }, r.port && !r.on || s.link.set && !s.link.on ? 3000 : 15000);
}
let radioAgain;

// YourBook link: neighbours with a box and a HopCell radio, see src/neighbour.
const linkWords = ["Waiting. Their box and their radio have to be on", "Connected", "A tower between you doesn't carry this. Its owner can turn it on", "The tower is saving power, or there is an emergency", "Out of reach of your tower"];
function drawLink(link) {
  const again = !link.set || Boolean(link.problem) && !link.waiting;
  $("#link-pair").hidden = !again;
  $("#link-scan-me").hidden = !link.waiting;
  // The picture stays the same until a radio has it.
  if (link.waiting && !linkDrawn) showLink().catch(() => {});
  if (!link.waiting) linkDrawn = false;
  $("#link-now").textContent = !link.set ? "With a HopCell radio on your Wi-Fi, you and your neighbours can call, back up and share without internet."
    : link.problem ? `${link.problem[0].toUpperCase()}${link.problem.slice(1)}.`
    : link.waiting ? "Waiting for your phone. This changes by itself once you have scanned it."
    : !link.on ? "Connecting…"
    : !link.tower ? "Your radio works, but it isn't on a tower now."
    : link.people.length ? "Your radio works. Friends who live there show up by themselves." : "Your radio works. Add your neighbour under Friends. Once you're friends and they have a radio too, the radios link by themselves.";
  $("#link-people").replaceChildren(...link.people.map((p) => el("li", {}, el("span", { className: "name", textContent: p.name }), el("br"), el("span", { className: p.state === 1 ? "linked" : "small", textContent: linkWords[p.state] ?? "" }))));
  $("#link-by-hand").hidden = !again && !link.waiting;
  $("#link-where").hidden = !link.problem;
  $("#link-stop").hidden = !link.set;
  $("#link-stop").textContent = link.waiting ? "Cancel" : "Stop using it";
}
let linkDrawn = false;
async function showLink() {
  linkDrawn = true;
  try { await drawCode($("#link-qr"), (await call("radio-pair", {})).code); } catch (error) { linkDrawn = false; throw error; }
}
$("#link-pair").onclick = (event) => attempt(event.target, async () => { await showLink(); await loadRadioSetup(); });
onSubmit("#link-form", async (form, { code, port }) => { await call("radio-link", { code, port }); form.reset(); setTimeout(() => loadRadioSetup().catch(() => {}), 2500); await loadRadioSetup(); });
$("#link-stop").onclick = (event) => attempt(event.target, async () => { await call("radio-link", {}); await loadRadioSetup(); });
onSubmit("#radio-wifi form", async (form, { address }) => { await call("radio-use", { port: /:\d/.test(address) ? address.trim() : address.trim() + ":5000", region: $("#radio-region").value }); await loadRadioSetup(); await refresh(); });
