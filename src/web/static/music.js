"use strict";
// The Music room and the player, which keeps playing in every room.

const song = (item) => ({ id: item.id, title: item.song?.title || item.name.replace(/\.[^.]+$/, ""), artist: item.song?.artist ?? "", album: item.song?.album ?? "", track: item.song?.track ?? 0, src: fileAddress(item) });
let tunes = [], tuneLists = [], queue = [], playing = -1, mixed = false;
const sound = $("#sound");

async function loadMusic() {
  const all = [];
  for (let skip = 0; ; skip += 500) {
    const found = await call("library?" + new URLSearchParams({ kind: "music", skip, limit: 500 }));
    all.push(...found.items);
    if (!found.items.length || all.length >= found.total) break;
  }
  tunes = all.map(song).sort((a, b) => a.artist.localeCompare(b.artist) || a.album.localeCompare(b.album) || a.track - b.track || a.title.localeCompare(b.title));
  tuneLists = await call("music", {});
  drawMusic();
  const offers = await call("music-friends", {});
  $("#music-theirs").hidden = !offers.length;
  $("#music-friends").replaceChildren(...offers.map((o) => el("details", {}, el("summary", { textContent: `${o.name}, from ${o.person}` }),
    tuneTable(o.tracks.map((t) => ({ ...t, src: "/api/music-play?" + new URLSearchParams({ owner: o.owner, list: o.id, item: t.id }) })), false))));
}

function tuneTable(all, mine, list) {
  return el("ol", { className: "plain tunes" }, ...all.map((t, n) => {
    const play = el("button", { type: "button", className: "tune" }, el("b", { textContent: t.title }), el("small", { textContent: [t.artist, t.album].filter(Boolean).join(", ") }));
    play.onclick = () => startQueue(all, n);
    const row = el("li", {}, play);
    if (mine) {
      const more = el("select", { ariaLabel: `More for ${t.title}` }, el("option", { value: "", textContent: "More" }), el("option", { value: "next", textContent: "Play next" }),
        ...tuneLists.filter((l) => l !== list).map((l) => el("option", { value: l.id, textContent: `Add to ${l.name}` })), el("option", { value: "new", textContent: "Add to a new playlist" }), ...(list ? [el("option", { value: "up", textContent: "Move up" }), el("option", { value: "out", textContent: "Take out of this playlist" })] : []));
      more.onchange = () => { const what = more.value; more.value = ""; attempt(null, () => tuneAction(what, t, list)); };
      row.append(more);
    }
    return row;
  }));
}
async function tuneAction(what, t, list) {
  if (what === "next") { queue.splice(playing + 1, 0, t); upNext = { at: playing + 1, asked: false }; if (playing < 0) playAt(0); return; }
  if (what === "up" || what === "out") {
    const items = [...list.items], n = items.indexOf(t.id);
    items.splice(n, 1);
    if (what === "up") items.splice(Math.max(0, n - 1), 0, t.id);
    await call("music-put", { ...list, items });
  } else if (what === "new") {
    const name = prompt("Name of the playlist", "");
    if (!name) return;
    await call("music-put", { id: "", name, items: [t.id], shared: false });
  } else {
    const to = tuneLists.find((l) => l.id === what);
    await call("music-put", { ...to, items: [...to.items, t.id] });
  }
  tuneLists = await call("music", {});
  drawMusic();
}
function drawMusic() {
  const words = $("#music-find").value.trim().toLowerCase(), known = new Map(tunes.map((t) => [t.id, t]));
  const found = tunes.filter((t) => !words || `${t.title} ${t.artist} ${t.album}`.toLowerCase().includes(words));
  $("#music-none").hidden = tunes.length > 0;
  $("#music-find").hidden = !tunes.length;
  const open = new Set([...document.querySelectorAll("#music-lists details[open]")].map((d) => d.dataset.id));
  $("#music-lists").replaceChildren(...tuneLists.map((l) => {
    const shared = el("input", { type: "checkbox", checked: l.shared });
    shared.onchange = () => attempt(shared, async () => { await call("music-put", { ...l, shared: shared.checked }); tuneLists = await call("music", {}); });
    const gone = el("button", { type: "button", className: "quiet danger", textContent: "Delete this playlist" });
    gone.onclick = () => { if (confirm(`Delete the playlist "${l.name}"? The music stays.`)) attempt(gone, async () => { await call("music-drop", { id: l.id }); tuneLists = await call("music", {}); drawMusic(); }); };
    const box = el("details", { open: open.has(l.id) }, el("summary", { textContent: `${l.name} (${l.items.length})` }), tuneTable(l.items.map((id) => known.get(id)).filter(Boolean), true, l),
      el("label", { className: "check" }, shared, "Friends can listen. Only share what you may share."), gone);
    box.dataset.id = l.id;
    return box;
  }));
  $("#music-all").replaceChildren(tuneTable(found.slice(0, 1000), true));
}
$("#music-find").oninput = drawMusic;
$("#music-mix").onclick = () => { if (tunes.length) { mixed = true; $("#player-mix").setAttribute("aria-pressed", "true"); startQueue(tunes, Math.floor(Math.random() * tunes.length)); } };

function startQueue(all, n) { queue = [...all]; playAt(n); }
function playAt(n) {
  if (n < 0 || n >= queue.length) return;
  playing = n;
  upNext = null;
  const t = queue[n];
  sound.src = t.src;
  sound.play().catch(() => {});
  $("#player").hidden = false;
  $("#player-title").textContent = t.title;
  $("#player-artist").textContent = t.artist;
  if (navigator.mediaSession) navigator.mediaSession.metadata = new MediaMetadata({ title: t.title, artist: t.artist, album: t.album });
}
// The next song is chosen shortly before it is needed, so its start can be here
// already. Asking for a little of a song makes the box's helper on this device
// fetch the rest, see src/replay.
const soon = 30; // seconds before the end
let upNext = null; // its place in the queue, and whether it was asked for
function pickNext() {
  upNext ??= { at: mixed && queue.length > 1 ? (playing + 1 + Math.floor(Math.random() * (queue.length - 1))) % queue.length : playing + 1, asked: false };
  return upNext;
}
const nextTune = () => playAt(pickNext().at);
sound.ontimeupdate = () => {
  if (!(sound.duration - sound.currentTime < soon)) return;
  const next = pickNext(), tune = queue[next.at];
  if (next.asked || !tune) return;
  next.asked = true;
  fetch(tune.src, { headers: { Range: "bytes=0-1" } }).then((r) => r.arrayBuffer()).catch(() => {}); // then it loads when it plays
};
sound.onended = nextTune;
sound.onerror = () => { if (sound.getAttribute("src")) notice("This can't be played right now."); };
$("#player-next").onclick = nextTune;
$("#player-back").onclick = () => sound.currentTime > 5 ? (sound.currentTime = 0) : playAt(playing - 1);
$("#player-mix").onclick = () => { mixed = !mixed; upNext = null; $("#player-mix").setAttribute("aria-pressed", String(mixed)); };
$("#player-stop").onclick = () => { sound.pause(); sound.removeAttribute("src"); sound.load(); queue = []; playing = -1; upNext = null; $("#player").hidden = true; };
for (const [action, go] of [["nexttrack", nextTune], ["previoustrack", () => playAt(playing - 1)]]) try { navigator.mediaSession?.setActionHandler(action, go); } catch { /* not in this browser */ }
