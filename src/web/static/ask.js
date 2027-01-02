"use strict";
// Ask: type or say what you want. YourBook answers with text, and does nothing
// at home or to other people before a tap.

const mostSound = 20; // seconds
$("#ask-open").onclick = () => { $("#ask").showModal(); $("#ask-words").focus(); };
$("#ask-close").onclick = () => $("#ask").close();
$("#ask").onclose = () => $("#ask-reply").replaceChildren();

async function askBox(body) {
  const slow = setTimeout(() => $("#ask-reply").replaceChildren(el("p", { textContent: "Thinking about it…" })), 1500);
  let a;
  try { a = await call("ask", body); } catch (error) { $("#ask-reply").replaceChildren(); throw error; } finally { clearTimeout(slow); }
  $("#ask-words").value = a.heard;
  const out = $("#ask-reply"), yes = (name, go) => { const b = el("button", { type: "button", className: "go", textContent: name }); b.onclick = () => attempt(b, async () => { await go(); out.replaceChildren(el("p", { textContent: "Done." })); }); return b; };
  out.replaceChildren(el("p", { className: "lead", textContent: a.say }));
  if (a.guess) out.append(el("p", { className: "small", textContent: "From the language model at your home. It can be wrong." }));
  if (a.do?.length) out.append(yes("Yes, do it", () => call("smart-do", { do: a.do })));
  if (a.call) out.append(yes("Call", async () => { $("#ask").close(); await callFriend(a.call); }));
  if (a.dial) out.append(yes("Call", async () => { $("#ask").close(); await dialNumber(a.dial); }));
  if (a.write) {
    const text = el("textarea", { value: a.text ?? "", rows: 3, maxLength: 4000, ariaLabel: "Message" });
    out.append(text, yes("Send", async () => { if (!text.value.trim()) throw new Error("Write something first."); await call("send", { kind: "chat", to: [a.write], subject: "", body: text.value }); await refresh(); }));
  }
  if (a.add) out.append(yes("Add it", () => addToShopping(a.add)));
  if (a.room) { $("#ask").close(); location.hash = a.room; }
  if (a.state) {
    out.append(el("p", { textContent: safety().text }), el("ul", { className: "plain" }, ...(a.disks ?? []).map((d) => el("li", { textContent: `${d.name || "Drive"}: ${healths[d.health]}${d.why ? `. ${d.why}` : ""}` }))));
  }
  if (a.find) {
    out.append(el("ul", { className: "plain" }, ...(a.hits ?? []).map((h) => {
      const b = el("button", { type: "button", className: "row-link" }, el("b", { textContent: h.title || (h.people ?? []).map(nameOf).join(", ") }), el("span", { className: "small", textContent: ` ${hitNames[h.kind]}` }), el("br"), h.piece);
      b.onclick = () => { $("#ask").close(); goTo(h); };
      return el("li", {}, b);
    })));
    const more = el("button", { type: "button", textContent: a.hits?.length ? "Search files and web pages too" : "Nothing in your documents and messages. Search files and web pages" });
    more.onclick = () => { $("#ask").close(); $("#find-words").value = a.find; if (roomNow() === "find") attempt(null, runFind); else location.hash = "find"; };
    out.append(more);
  }
}
onSubmit("#ask-form", (form, { words }) => askBox({ words, sound: null, model: "" }));

async function addToShopping(text) {
  const papers = await call("desk", {}), old = papers.find((p) => p.kind === "list" && /shop|grocer|épicerie|courses/i.test(p.title));
  const paper = old ? await call("desk-open", { owner: "", id: old.id }) : { id: "", kind: "list", title: "Shopping list", body: { info: {}, rows: [] }, version: 0 };
  paper.body.rows = [...(paper.body.rows ?? []).filter((r) => r.text || r.done), { id: newID(), text, done: false }];
  await call("desk-save", { owner: "", paper });
}

// The microphone is on between two taps. What was said becomes a WAV file here,
// and text on the person's own box.
let hearing = null;
async function recordShort(button, during, after, use) {
  const kind = ["audio/webm;codecs=opus", "audio/ogg;codecs=opus", "audio/mp4"].find((k) => window.MediaRecorder?.isTypeSupported(k));
  if (!kind) throw new Error("This browser can't record sound.");
  let mic;
  try { mic = await navigator.mediaDevices.getUserMedia({ audio: { noiseSuppression: true, echoCancellation: true } }); } catch { throw new Error("YourBook needs your permission to use the microphone."); }
  const parts = [];
  hearing = new MediaRecorder(mic, { mimeType: kind });
  hearing.ondataavailable = (e) => parts.push(e.data);
  const ended = new Promise((resolve) => { hearing.onstop = resolve; }), limit = setTimeout(() => hearing?.stop(), mostSound * 1000);
  hearing.start();
  button.textContent = during;
  await ended;
  clearTimeout(limit);
  for (const t of mic.getTracks()) t.stop();
  hearing = null;
  button.textContent = after;
  await use(await asWAV(new Blob(parts)));
}
$("#ask-say").onclick = (event) => attempt(null, async () => {
  if (hearing) { hearing.stop(); return; }
  await recordShort(event.target, "Done talking", "Talk", async (sound) => {
    $("#ask-reply").replaceChildren(el("p", { textContent: "Listening to it…" }));
    try {
      await askBox({ words: "", sound, model: "" });
    } catch (error) {
      $("#ask-reply").replaceChildren(el("p", { className: "bad", textContent: error.message }));
    }
  });
});

async function asWAV(blob) {
  const rate = 16000, context = new AudioContext(), sound = await context.decodeAudioData(await blob.arrayBuffer());
  await context.close();
  const offline = new OfflineAudioContext(1, Math.ceil(Math.min(mostSound, sound.duration) * rate), rate), source = offline.createBufferSource();
  source.buffer = sound;
  source.connect(offline.destination);
  source.start();
  const samples = (await offline.startRendering()).getChannelData(0), bytes = new Uint8Array(44 + samples.length * 2), view = new DataView(bytes.buffer);
  const word = (at, text) => { for (let i = 0; i < text.length; i++) bytes[at + i] = text.charCodeAt(i); };
  word(0, "RIFF"); view.setUint32(4, 36 + samples.length * 2, true); word(8, "WAVEfmt "); view.setUint32(16, 16, true); view.setUint16(20, 1, true); view.setUint16(22, 1, true);
  view.setUint32(24, rate, true); view.setUint32(28, rate * 2, true); view.setUint16(32, 2, true); view.setUint16(34, 16, true); word(36, "data"); view.setUint32(40, samples.length * 2, true);
  samples.forEach((s, i) => view.setInt16(44 + i * 2, Math.max(-1, Math.min(1, s)) * 32767, true));
  let text = "";
  for (let i = 0; i < bytes.length; i += 8192) text += String.fromCharCode(...bytes.subarray(i, i + 8192));
  return btoa(text);
}

// Lights, plugs and scenes, in the Hardware room.
let smartNow = { things: [], scenes: [] };
async function loadSmart() {
  const s = smartNow = await call("smart", {});
  $("#smart-setup").hidden = !s.may;
  $("#smart-none").hidden = s.things.length > 0;
  $("#smart-list").replaceChildren(...s.things.filter((t) => s.may || !t.hidden).map((t) => {
    const go = (name, on) => { const b = el("button", { type: "button", textContent: name }); b.onclick = () => attempt(b, () => call("smart-do", { do: [{ id: t.id, on, bright: Number(bright?.value ?? 0) }] })); return b; };
    const bright = t.dims ? el("input", { type: "range", min: 1, max: 100, value: 100, ariaLabel: `Brightness of ${t.name}` }) : null;
    if (bright) bright.onchange = () => attempt(bright, () => call("smart-do", { do: [{ id: t.id, on: true, bright: Number(bright.value) }] }));
    const edit = el("button", { type: "button", className: "quiet", textContent: "Rename", hidden: !s.may });
    edit.onclick = () => { const name = prompt("What do you call it? Leave it empty to remove it.", t.name); if (name !== null) attempt(edit, async () => { await call("smart-change", { id: t.id, name, hidden: t.hidden ?? false }); await loadSmart(); }); };
    return el("li", {}, el("span", { className: "grow", textContent: t.name }), bright ?? "", go("On", true), go("Off", false), edit);
  }));
  $("#smart-scenes").replaceChildren(...s.scenes.map((scene) => {
    const b = el("button", { type: "button", textContent: scene.name }), drop = el("button", { type: "button", className: "quiet", textContent: "Delete", ariaLabel: `Delete ${scene.name}`, hidden: !s.may });
    b.onclick = () => attempt(b, () => call("smart-do", { do: scene.do }));
    drop.onclick = () => attempt(drop, async () => { await call("smart-scene", { scene: { name: scene.name, do: [] } }); await loadSmart(); });
    return el("span", {}, b, drop);
  }));
  $("#scene-things").replaceChildren(...s.things.map((t) => el("label", {}, t.name, el("select", { name: t.id }, el("option", { value: "", textContent: "Leave it" }), el("option", { value: "on", textContent: "On" }), ...(t.dims ? [el("option", { value: "30", textContent: "On, 30%" }), el("option", { value: "60", textContent: "On, 60%" })] : []), el("option", { value: "off", textContent: "Off" })))));
  const sp = s.speech;
  const lacking = !sp.program && !sp.can; // it has to be installed by hand
  $("#speech-state").replaceChildren(...(s.helped ? ["Another computer at home understands speech for your box."]
    : sp.busy ? ["Getting what your box needs to understand speech. You can close this page meanwhile."]
    : sp.program && sp.model ? ["Your box understands speech. Open Ask, and press Talk."]
    : lacking ? ["To talk to YourBook, this box needs the free program whisper.cpp: ", el("a", { href: sp.site, target: "_blank", rel: "noreferrer noopener", textContent: "get it here" })]
    : ["Your box can learn to understand speech. Then you can talk to YourBook, and nothing you say leaves your home."]));
  if (sp.problem) $("#speech-state").append(" ", sp.problem[0].toUpperCase() + sp.problem.slice(1) + ".");
  const learn = el("button", { type: "button", className: "go", textContent: `Set it up, about ${sp.mb} MB to download` });
  learn.onclick = () => attempt(learn, async () => { await call("speech-get", {}); await loadSmart(); });
  $("#speech-get").replaceChildren(...(s.helped || !s.may ? [] : sp.busy ? [el("progress", { max: 1, value: sp.part, ariaLabel: "How far it is" })] : sp.program && sp.model || lacking ? [] : [learn]));
  if (sp.busy && roomNow() === "gear") setTimeout(() => loadSmart().catch(() => {}), 3000);
}
$("#smart-find").onclick = (event) => attempt(event.target, async () => { const before = smartNow.things.length; await call("smart-find", {}); await loadSmart(); if (smartNow.things.length === before) notice("Nothing new was found. Only Shelly, Tasmota and WLED are found this way."); });
onSubmit("#smart-bridge", async (form, v) => { await call("smart-bridge", { kind: v.kind, address: v.address, key: v.key }); form.reset(); await loadSmart(); });
$("#smart-bridge").elements.kind.onchange = (event) => { $("#smart-key").hidden = event.target.value !== "homeassistant"; };
onSubmit("#scene-form", async (form, { name, ...rest }) => {
  const todo = Object.entries(rest).filter(([, v]) => v).map(([id, v]) => ({ id, on: v !== "off", bright: Number(v) || 0 }));
  if (!todo.length) throw new Error("Choose what the scene does.");
  await call("smart-scene", { scene: { name, do: todo } });
  form.reset();
  await loadSmart();
});
