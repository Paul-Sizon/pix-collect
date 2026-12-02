// Landing page: routing between the overview and the dashboard, plus the
// small motion pieces. Everything decorative stops under reduced motion.

const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const reduce = matchMedia("(prefers-reduced-motion: reduce)").matches;
const finePointer = matchMedia("(hover: hover) and (pointer: fine)").matches;

// ---------- routing: "" is the landing page, #demo is the dashboard.
// Section anchors (#how, #gaps, #rollout) scroll within the landing page.

const sections = new Set(["how", "gaps", "rollout"]);
function route() {
  const h = location.hash.slice(1);
  if (sections.has(h)) return "landing";
  return h === "demo" ? "app" : "landing";
}
function apply(view) {
  $("#landing").hidden = view !== "landing";
  $("#app").hidden = view !== "app";
  document.title = view === "app" ? "pix-collect · live demo" : "pix-collect · invoice to Pix, live";
}
let current = route();
apply(current);
if (current === "landing" && sections.has(location.hash.slice(1))) {
  requestAnimationFrame(() => document.getElementById(location.hash.slice(1))?.scrollIntoView());
}

addEventListener("hashchange", () => {
  const next = route();
  const h = location.hash.slice(1);
  if (next === current) {
    if (sections.has(h)) document.getElementById(h)?.scrollIntoView({ behavior: reduce ? "auto" : "smooth" });
    return;
  }
  current = next;
  const swap = () => {
    apply(next);
    if (sections.has(h)) document.getElementById(h)?.scrollIntoView();
    else scrollTo(0, 0);
    if (next === "landing") requestAnimationFrame(drawBeams);
  };
  if (document.startViewTransition && !reduce) document.startViewTransition(swap);
  else swap();
});

// ---------- reveal on scroll

const io = new IntersectionObserver((entries) => {
  for (const e of entries) {
    if (!e.isIntersecting) continue;
    e.target.classList.add("in");
    io.unobserve(e.target);
    e.target.dispatchEvent(new Event("reveal"));
  }
}, { rootMargin: "0px 0px -60px 0px" });
$$(".lp .rv").forEach((el) => io.observe(el));

// ---------- word rotate

const words = $$(".rotator > span");
let wi = 0;
if (!reduce && words.length > 1) {
  setInterval(() => {
    if (document.hidden || $("#landing").hidden) return;
    const prev = words[wi];
    wi = (wi + 1) % words.length;
    prev.classList.replace("on", "off");
    setTimeout(() => prev.classList.remove("off"), 320);
    words[wi].classList.add("on");
  }, 2600);
}

// ---------- cursor glow in the hero (eased toward the pointer)

const hero = $(".hero");
const glow = $(".glow");
if (finePointer && !reduce) {
  let tx = 0, ty = 0, x = 0, y = 0, raf = 0;
  const step = () => {
    x += (tx - x) * 0.08;
    y += (ty - y) * 0.08;
    glow.style.setProperty("--gx", `${x}px`);
    glow.style.setProperty("--gy", `${y}px`);
    raf = Math.abs(tx - x) + Math.abs(ty - y) > 0.5 ? requestAnimationFrame(step) : 0;
  };
  hero.addEventListener("pointermove", (e) => {
    const r = hero.getBoundingClientRect();
    tx = e.clientX - r.left;
    ty = e.clientY - r.top;
    if (!raf) raf = requestAnimationFrame(step);
  });
  const r = hero.getBoundingClientRect();
  x = tx = r.width * 0.3; y = ty = 120;
  step();
}

// ---------- hero story: message, QR, paid, event, ledger, then loop

const steps = $$(".hero-art [data-step]").sort((a, b) => a.dataset.step - b.dataset.step);
function playStory() {
  if (reduce) { steps.forEach((s) => s.classList.add("show")); return; }
  const delays = [300, 1100, 2600, 3300, 4100];
  steps.forEach((s, i) => setTimeout(() => s.classList.add("show"), delays[i] ?? i * 700));
  setTimeout(() => {
    steps.slice().reverse().forEach((s, i) => setTimeout(() => s.classList.remove("show"), i * 70));
    setTimeout(playStory, 900);
  }, 8200);
}
playStory();

// ---------- animated beams between the flow nodes

const beams = $("#beams");
const svg = $(".beam-svg", beams);
const links = [
  ["csv", "hub", 0],
  ["hub", "api", 0.4],
  ["api", "hub", 1.5],
  ["hub", "payer", 0.8],
  ["hub", "erp", 1.2],
];
function drawBeams() {
  if (!beams || beams.offsetParent === null) return;
  const box = beams.getBoundingClientRect();
  const center = (n) => {
    const r = $(`[data-n="${n}"] .ni`, beams).getBoundingClientRect();
    return { x: r.left - box.left + r.width / 2, y: r.top - box.top + r.height / 2, w: r.width / 2 };
  };
  const ns = "http://www.w3.org/2000/svg";
  svg.setAttribute("viewBox", `0 0 ${box.width} ${box.height}`);
  svg.innerHTML = `<defs>
    <linearGradient id="bg-f" gradientUnits="userSpaceOnUse" x1="0" x2="${box.width}" y1="0" y2="0">
      <stop offset="0" stop-color="#2cc2b1" stop-opacity="0"/><stop offset=".35" stop-color="#2cc2b1"/><stop offset=".7" stop-color="#7cb7ff"/><stop offset="1" stop-color="#7cb7ff" stop-opacity=".2"/>
    </linearGradient>
    <linearGradient id="bg-r" gradientUnits="userSpaceOnUse" x1="${box.width}" x2="0" y1="0" y2="0">
      <stop offset="0" stop-color="#f3b14f" stop-opacity="0"/><stop offset=".5" stop-color="#f3b14f"/><stop offset="1" stop-color="#2cc2b1" stop-opacity=".3"/>
    </linearGradient></defs>`;
  for (const [from, to, delay] of links) {
    const a = center(from), b = center(to);
    const reverse = a.x > b.x;
    const x1 = a.x + (reverse ? -a.w : a.w), x2 = b.x + (reverse ? b.w : -b.w);
    const midX = (x1 + x2) / 2;
    const bend = reverse ? 14 : 0; // the poll beam runs just under the create beam
    const d = `M ${x1} ${a.y + bend} C ${midX} ${a.y + bend}, ${midX} ${b.y + bend}, ${x2} ${b.y + bend}`;
    if (!reverse) {
      const base = document.createElementNS(ns, "path");
      base.setAttribute("d", d); base.setAttribute("class", "base");
      svg.appendChild(base);
    }
    const run = document.createElementNS(ns, "path");
    run.setAttribute("d", d);
    run.setAttribute("class", "run");
    run.setAttribute("pathLength", "1000");
    run.setAttribute("stroke", reverse ? "url(#bg-r)" : "url(#bg-f)");
    run.style.animationDelay = `${delay}s`;
    svg.appendChild(run);
  }
}
if (beams) {
  new ResizeObserver(() => drawBeams()).observe(beams);
  drawBeams();
}

// ---------- spotlight on the bento cards

const bento = $("#bento");
if (bento && finePointer) {
  bento.addEventListener("pointermove", (e) => {
    for (const c of bento.children) {
      const r = c.getBoundingClientRect();
      c.style.setProperty("--x", `${e.clientX - r.left}px`);
      c.style.setProperty("--y", `${e.clientY - r.top}px`);
    }
  });
}

// mini feed inside the wide card: events arrive one at a time
const mini = $$(".mini-feed li");
const wide = $(".cell.wide");
wide?.addEventListener("reveal", () => {
  mini.forEach((li, i) => setTimeout(() => li.classList.add("show"), reduce ? 0 : 400 + i * 450));
});

// ---------- number ticker

function tick(el) {
  const to = Number(el.dataset.to);
  if (reduce || to === 0) { el.textContent = to; return; }
  const start = performance.now(), dur = 1200;
  const frame = (t) => {
    const p = Math.min(1, (t - start) / dur);
    el.textContent = Math.round(to * (1 - Math.pow(1 - p, 4)));
    if (p < 1) requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
}
$$(".tick").forEach((el) => {
  const host = el.closest(".rv");
  host?.addEventListener("reveal", () => setTimeout(() => tick(el), 200), { once: true });
});

// ---------- tilt the screenshot toward the pointer

const shot = $("#shot");
if (shot && finePointer && !reduce) {
  shot.addEventListener("pointermove", (e) => {
    const r = shot.getBoundingClientRect();
    const px = (e.clientX - r.left) / r.width - 0.5;
    const py = (e.clientY - r.top) / r.height - 0.5;
    shot.style.setProperty("--ry", `${px * 5}deg`);
    shot.style.setProperty("--rx", `${-py * 4}deg`);
  });
  shot.addEventListener("pointerleave", () => {
    shot.style.setProperty("--ry", "0deg");
    shot.style.setProperty("--rx", "0deg");
  });
}

// ---------- marquee: duplicate the chips so the loop is seamless

const track = $(".track-m");
if (track) {
  for (const chip of [...track.children]) {
    const c = chip.cloneNode(true);
    c.setAttribute("aria-hidden", "true");
    track.appendChild(c);
  }
}
