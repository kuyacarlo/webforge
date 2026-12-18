// Shared site behaviors: toast messages, pricing tabs, contact form, demo.
(function () {
  "use strict";

  // Toast used by changelog and education pages.
  var toast = document.getElementById("toast");
  if (toast) {
    var toastText = document.getElementById("toast-text");
    var toastTimer = null;
    function showToast(msg) {
      toastText.textContent = msg;
      toast.hidden = false;
      clearTimeout(toastTimer);
      toastTimer = setTimeout(function () { toast.hidden = true; }, 6000);
    }
    document.querySelectorAll("[data-toast]").forEach(function (el) {
      el.addEventListener("click", function () { showToast(el.getAttribute("data-toast")); });
    });
    document.getElementById("toast-close").addEventListener("click", function () {
      toast.hidden = true;
      clearTimeout(toastTimer);
    });
  }

  // Pricing: Cloud / Self-hosted tabs and Monthly / Yearly radio.
  var pricingRoot = document.querySelector("[data-pricing]");
  if (pricingRoot) {
    var state = { mode: "cloud", yearly: true, open: 0 };

    var plans = {
      cloud: [
        { name: "Community", who: "For open-source projects and kicking the tires.", price: "Free", unit: "", note: "Public repositories only", cta: "Sign up free", href: "/signup", lead: "Includes:",
          items: ["[HOURS] core-hours / month", "Small machines (2 vCPU · 4 GB)", "devcontainer.json support", "Browser editor and port forwarding", "Idle auto-stop"] },
        { name: "Maker", who: "For one developer who lives in their workspaces.", price: "[PRICE]", unit: "/ month", note: "", cta: "Get Maker", href: "/signup", lead: "Everything in Community, plus:",
          items: ["Private repositories", "[HOURS] core-hours / month", "Up to 8 vCPU · 16 GB", "Prebuilds on push", "Public share links for demos"] },
        { name: "Team", who: "For small teams working on the same code.", price: "[PRICE]", unit: "/ user / month", note: "", cta: "Start 30-day trial", href: "/signup", hi: true, lead: "Everything in Maker, plus:",
          items: ["Live PR twins for reviewers", "Org-wide port sharing", "Per-group spend limits", "Admin dashboard"] },
        { name: "Business", who: "For companies with security and compliance needs.", price: "Custom", unit: "", note: "Annual contract", cta: "Contact sales", href: "contact.html", lead: "Everything in Team, plus:",
          items: ["SSO (SAML, OIDC) and SCIM", "Audit log export", "Bring your own runners", "Data residency options", "Priority support and SLA"] }
      ],
      self: [
        { name: "Self-hosted", who: "Run WebForge on your own server. Open source.", price: "Free", unit: "", note: "No user limit", cta: "Install now", href: "selfhost.html", lead: "Includes:",
          items: ["Public and private repositories", "Unlimited users and workspaces", "One host with Docker", "Base config + devcontainer.json", "Community forum"] },
        { name: "Self-hosted Business", who: "For teams that run it in production.", price: "[PRICE]", unit: "/ user / year", note: "License key, billed yearly", cta: "Start 30-day trial", href: "selfhost.html", hi: true, lead: "Everything in Self-hosted, plus:",
          items: ["Prebuilds and live PR twins", "SSO (SAML, OIDC) and SCIM", "Audit log export", "Multi-host and Kubernetes", "Email support and LTS releases"] },
        { name: "Self-hosted Enterprise", who: "For regulated and air-gapped environments.", price: "Custom", unit: "", note: "Annual contract", cta: "Contact sales", href: "contact.html", lead: "Everything in Business, plus:",
          items: ["Air-gapped install bundle", "gVisor sandboxing", "Dedicated support engineer", "SLA", "Custom terms"] }
      ]
    };

    var Y = "✓", N = "—";
    var specs = {
      cloud: [
        ["g", "Workspaces"],
        ["Repositories", "Public only", "Public + private", "Public + private", "Public + private"],
        ["Included compute", "[HOURS] core-h", "[HOURS] core-h", "[HOURS] core-h / user", "Custom"],
        ["Largest machine", "2 vCPU · 4 GB", "8 vCPU · 16 GB", "16 vCPU · 32 GB", "Custom"],
        ["devcontainer.json and Features", Y, Y, Y, Y],
        ["Idle auto-stop", Y, Y, Y, Y],
        ["Prebuilds on push", N, Y, Y, Y],
        ["Live PR twins", N, N, Y, Y],
        ["g", "Collaboration"],
        ["Users", "1", "1", "Per seat", "Per seat"],
        ["Port sharing", "Private", "Private, public link", "Private, org, public", "Private, org, public"],
        ["Spend limits", N, N, Y, Y],
        ["g", "Security"],
        ["SSO (SAML, OIDC) and SCIM", N, N, N, Y],
        ["Audit log export", N, N, N, Y],
        ["Bring your own runners", N, N, N, Y],
        ["g", "Support"],
        ["Support", "Community", "Email", "Email", "Priority + SLA"]
      ],
      self: [
        ["g", "Workspaces"],
        ["Repositories", "Public + private", "Public + private", "Public + private"],
        ["Users", "Unlimited", "Per seat", "Per seat"],
        ["Hosts", "1", "Multi-host, Kubernetes", "Multi-host, Kubernetes"],
        ["Prebuilds and live PR twins", N, Y, Y],
        ["g", "Security"],
        ["SSO (SAML, OIDC) and SCIM", N, Y, Y],
        ["Audit log export", N, Y, Y],
        ["gVisor sandboxing", N, N, Y],
        ["Air-gapped install bundle", N, N, Y],
        ["g", "Support"],
        ["Support", "Community", "Email + LTS releases", "Dedicated engineer + SLA"]
      ]
    };

    var faqs = [
      ["What is the difference between Cloud and Self-hosted?", "Cloud runs on our servers, so you pay for seats and compute. Self-hosted runs on your hardware; the core is free and paid licenses add team and security features."],
      ["Why is Cloud Community public repos only?", "Open-source work should never have to pay. Private code usually means you are building something for yourself or a company, so that is where paid plans start."],
      ["What is a core-hour?", "One vCPU running for one hour. A 2 vCPU workspace open for 3 hours uses 6 core-hours. Stopped workspaces use none."],
      ["Which Git hosts work?", "GitHub, GitLab, Forgejo and Gitea, on their cloud services or self-hosted."],
      ["Can I move from Cloud to Self-hosted later?", "Yes. Both read the same config files, so your repos and devcontainer.json work unchanged."]
    ];

    function el(tag, cls, text) {
      var e = document.createElement(tag);
      if (cls) e.className = cls;
      if (text != null) e.textContent = text;
      return e;
    }

    var plansEl = document.getElementById("plans");
    var rowsEl = document.getElementById("cmp-rows");
    var headsEl = document.getElementById("cmp-heads");
    var cmpTitle = document.getElementById("cmp-title");
    var modeNote = document.getElementById("mode-note");
    var periodWrap = document.getElementById("period-wrap");
    var faqEl = document.getElementById("faq-list");

    function cellClass(v, hi) {
      var c = "px-3.5 py-3";
      if (v === N) return c + " text-[#8A929E]" + (hi ? " bg-[#0F1A2B]" : "");
      if (v === Y) return c + " font-semibold text-text" + (hi ? " bg-[#0F1A2B]" : "");
      return c + " text-text" + (hi ? " bg-[#0F1A2B]" : "");
    }

    function render() {
      var cloud = state.mode === "cloud";
      var y = state.yearly;

      // Mark the selected mode and period buttons.
      document.querySelectorAll("[data-mode]").forEach(function (b) {
        var on = b.getAttribute("data-mode") === state.mode;
        b.setAttribute("aria-selected", on ? "true" : "false");
        b.classList.toggle("bg-accent", on);
        b.classList.toggle("text-on-accent", on);
        b.classList.toggle("bg-transparent", !on);
        b.classList.toggle("text-text-2", !on);
      });
      document.querySelectorAll("[data-period]").forEach(function (b) {
        var on = (b.getAttribute("data-period") === "yearly") === y;
        b.setAttribute("aria-checked", on ? "true" : "false");
        b.classList.toggle("bg-[#242D3A]", on);
        b.classList.toggle("text-text", on);
        b.classList.toggle("bg-transparent", !on);
        b.classList.toggle("text-text-2", !on);
      });

      // Period toggle only affects Cloud plan notes.
      periodWrap.style.display = cloud ? "" : "none";
      modeNote.textContent = cloud ? "We run it. Pay for seats and compute." : "You run it on your hardware. Pay only for licenses and support.";

      // Plan cards.
      plansEl.textContent = "";
      plans[cloud ? "cloud" : "self"].forEach(function (p) {
        var note = p.note;
        if (cloud && (p.name === "Maker" || p.name === "Team")) {
          note = y ? "1 user · billed yearly" : "1 user · billed monthly";
          if (p.name === "Team") note = y ? "Billed yearly · usage above quota billed hourly" : "Billed monthly · usage above quota billed hourly";
        }
        var card = el("section", "flex flex-col gap-5 rounded-2xl border p-7 " + (p.hi ? "border-accent bg-[#0F1A2B]" : "border-border bg-surface"));
        var head = el("div", "flex flex-col gap-1.5");
        var titleRow = el("div", "flex flex-wrap items-center gap-2");
        titleRow.appendChild(el("h2", "m-0 text-xl font-semibold", p.name));
        if (p.tag) titleRow.appendChild(el("span", "rounded-full bg-surface-hover px-2 py-0.5 text-base text-text-2", p.tag));
        head.appendChild(titleRow);
        head.appendChild(el("span", "text-base leading-[1.5] text-text-3", p.who));
        card.appendChild(head);
        var price = el("div", "flex min-h-16 flex-col gap-0.5");
        var pr = el("div", "flex items-baseline gap-1.5");
        pr.appendChild(el("span", "font-display text-4xl font-semibold", p.price));
        if (p.unit) pr.appendChild(el("span", "text-base text-text-3", p.unit));
        price.appendChild(pr);
        if (note) price.appendChild(el("span", "text-base text-text-3", note));
        card.appendChild(price);
        var btn = el("a", "flex min-h-[2.875rem] items-center justify-center rounded-[0.625rem] font-semibold no-underline " + (p.hi ? "bg-accent text-on-accent" : "border border-border-strong text-text"), p.cta);
        btn.href = p.href;
        card.appendChild(btn);
        var body = el("div", "flex flex-1 flex-col gap-2.5");
        body.appendChild(el("span", "text-base font-medium text-text", p.lead));
        var ul = el("ul", "m-0 flex list-none flex-col gap-2.5 p-0");
        p.items.forEach(function (it) {
          var li = el("li", "flex gap-2.5 text-base leading-[1.5] text-text-2");
          var svgNS = "http://www.w3.org/2000/svg";
          var svg = document.createElementNS(svgNS, "svg");
          svg.setAttribute("viewBox", "0 0 24 24");
          svg.setAttribute("fill", "none");
          svg.setAttribute("stroke", "#4C9AFF");
          svg.setAttribute("stroke-width", "1.5");
          svg.setAttribute("stroke-linecap", "round");
          svg.setAttribute("stroke-linejoin", "round");
          svg.setAttribute("aria-hidden", "true");
          svg.setAttribute("class", "mt-0.5 h-[1em] w-[1em] flex-none");
          var path = document.createElementNS(svgNS, "path");
          path.setAttribute("d", "M5 12l5 5L20 7");
          svg.appendChild(path);
          li.appendChild(svg);
          li.appendChild(document.createTextNode(it));
          ul.appendChild(li);
        });
        body.appendChild(ul);
        card.appendChild(body);
        plansEl.appendChild(card);
      });

      // Compare table.
      cmpTitle.textContent = cloud ? "Compare Cloud plans" : "Compare self-hosted plans";
      headsEl.textContent = "";
      // Empty first header keeps plan names above their own columns.
      var featTh = el("th", "w-[32%] px-5 py-3.5 font-medium text-text-3");
      featTh.appendChild(el("span", "sr-only", "Feature"));
      headsEl.appendChild(featTh);
      var cols = cloud ? ["Community", "Maker", "Team", "Business"] : ["Self-hosted", "Self-hosted Business", "Self-hosted Enterprise"];
      cols.forEach(function (n) {
        headsEl.appendChild(el("th", "px-3.5 py-3.5 font-semibold", n));
      });

      rowsEl.textContent = "";
      var spec = specs[cloud ? "cloud" : "self"];
      spec.forEach(function (r) {
        if (r[0] === "g") {
          var gtr = el("tr", "border-t border-border bg-raised");
          var gth = el("th", "px-5 py-3 text-left text-base font-medium text-text-3", r[1]);
          gth.colSpan = cols.length + 1;
          gtr.appendChild(gth);
          rowsEl.appendChild(gtr);
          return;
        }
        var tr = el("tr", "border-t border-[#1C2430]");
        tr.appendChild(el("td", "px-5 py-3", r[0]));
        for (var i = 1; i < r.length; i++) {
          var td = el("td", cellClass(r[i], i === 3));
          td.textContent = r[i];
          tr.appendChild(td);
        }
        rowsEl.appendChild(tr);
      });

      // FAQ.
      faqEl.textContent = "";
      faqs.forEach(function (q, i) {
        var open = state.open === i;
        var wrap = el("div", "rounded-xl border border-border bg-surface");
        var btn = el("button", "flex min-h-[3.5rem] w-full cursor-pointer items-center justify-between gap-3 border-0 bg-transparent px-5 text-left font-medium text-text");
        btn.setAttribute("aria-expanded", open ? "true" : "false");
        btn.appendChild(document.createTextNode(q[0]));
        var sign = el("span", "text-xl text-text-3", open ? "−" : "+");
        sign.setAttribute("aria-hidden", "true");
        btn.appendChild(sign);
        btn.addEventListener("click", function () {
          state.open = open ? -1 : i;
          render();
        });
        wrap.appendChild(btn);
        if (open) wrap.appendChild(el("p", "m-0 px-5 pb-4 leading-[1.6] text-text-2", q[1]));
        faqEl.appendChild(wrap);
      });
    }

    document.querySelectorAll("[data-mode]").forEach(function (b) {
      b.addEventListener("click", function () { state.mode = b.getAttribute("data-mode"); render(); });
    });
    document.querySelectorAll("[data-period]").forEach(function (b) {
      b.addEventListener("click", function () { state.yearly = b.getAttribute("data-period") === "yearly"; render(); });
    });
    render();
  }

  // Self-host install: script / compose tabs with copy button.
  var installCode = document.getElementById("install-code");
  if (installCode) {
    var snippets = {
      script: "curl -fsSL [INSTALL URL] | sh\n\n# the installer asks for:\n#   dashboard domain     webforge.your.host\n#   workspace domain     ws.your.host\n#   Git provider         github | gitlab | forgejo | gitea\n#   Git host URL         https://github.com\n#   OAuth client ID / secret",
      compose: "services:\n  webforge:\n    image: [IMAGE]:latest\n    environment:\n      WEBFORGE_URL: https://webforge.your.host\n      WEBFORGE_WS_DOMAIN: ws.your.host\n      GIT_PROVIDER: github\n      GIT_URL: https://github.com\n      OAUTH_CLIENT_ID: ${OAUTH_CLIENT_ID}\n      OAUTH_CLIENT_SECRET: ${OAUTH_CLIENT_SECRET}\n    volumes:\n      - /var/run/docker.sock:/var/run/docker.sock\n      - ./data:/var/lib/webforge\n  db:\n    image: postgres:17\n  caddy:\n    image: caddy:2\n    ports: [\"80:80\", \"443:443\"]"
    };
    var copyBtn = document.getElementById("install-copy");
    document.querySelectorAll("[data-install-tab]").forEach(function (b) {
      b.addEventListener("click", function () {
        var tab = b.getAttribute("data-install-tab");
        installCode.textContent = snippets[tab];
        copyBtn.textContent = "Copy";
        document.querySelectorAll("[data-install-tab]").forEach(function (o) {
          var on = o === b;
          o.setAttribute("aria-selected", on ? "true" : "false");
          o.classList.toggle("border-accent", on);
          o.classList.toggle("text-text", on);
          o.classList.toggle("border-transparent", !on);
          o.classList.toggle("text-text-3", !on);
        });
      });
    });
    copyBtn.addEventListener("click", function () {
      var text = installCode.textContent;
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () { copyBtn.textContent = "Copied"; });
      } else {
        var ta = document.createElement("textarea");
        ta.value = text;
        document.body.appendChild(ta);
        ta.select();
        document.execCommand("copy");
        document.body.removeChild(ta);
        copyBtn.textContent = "Copied";
      }
    });
  }

  // Education pilot form.
  var pilotForm = document.getElementById("pilot-form");
  if (pilotForm) {
    pilotForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var ok = true;
      pilotForm.querySelectorAll("[required]").forEach(function (input) {
        var bad = !input.value.trim() || (input.type === "email" && !/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(input.value));
        input.setAttribute("aria-invalid", bad ? "true" : "false");
        if (bad) ok = false;
      });
      if (!ok) return;
      pilotForm.hidden = true;
      document.getElementById("pilot-sent").hidden = false;
    });
  }

  // Contact form: client-side validation, then a sent state.
  var contactForm = document.getElementById("contact-form");
  if (contactForm) {
    var sentBox = document.getElementById("contact-sent");
    contactForm.addEventListener("submit", function (e) {
      e.preventDefault();
      var ok = true;
      contactForm.querySelectorAll("[required]").forEach(function (input) {
        var bad = !input.value.trim() || (input.type === "email" && !/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(input.value));
        input.setAttribute("aria-invalid", bad ? "true" : "false");
        if (bad) ok = false;
      });
      if (!ok) return;
      contactForm.hidden = true;
      sentBox.hidden = false;
    });
  }

  // Home demo: 3 chapters, 8s each, auto-advance, pause, reduced-motion aware.
  var demoTabs = document.getElementById("demo-tabs");
  if (demoTabs) {
    var demo = { t: 0, playing: true };
    try {
      if (window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
        demo.playing = false;
        demo.t = 85;
      }
    } catch (e) {}

    var L = 100, MAX = 300;
    var playBtn = document.getElementById("demo-play");
    var stage = document.getElementById("demo-stage");
    var bar = document.getElementById("demo-bar");

    var chapterMeta = [
      { title: "Code", blurb: "Open any repo. Toolchain and extensions come from devcontainer.json." },
      { title: "Run", blurb: "Start the server. The port gets a private URL, previewed beside your code." },
      { title: "Review", blurb: "Open a PR. On Team plans, reviewers get a live twin of your workspace in one click." }
    ];

    var C = { kw: "#E39B7B", fn: "#F5C46B", str: "#5EE0A0", tx: "#B3BDCA", cm: "#95A1B0", ty: "#C4B5FD" };
    var fixed = [
      [["package", "kw"], [" main", "tx"]],
      [["", "tx"]],
      [["func", "kw"], [" ", "tx"], ["main", "fn"], ["() {", "tx"]],
      [["\ttr := tracker.", "tx"], ["Load", "fn"], ["(", "tx"], ['"data/routes.geojson"', "str"], [")", "tx"]],
      [["\tmux := http.", "tx"], ["NewServeMux", "fn"], ["()", "tx"]],
      [["\tmux.", "tx"], ["HandleFunc", "fn"], ["(", "tx"], ['"GET /api/jeeps"', "str"], [", listJeeps(tr))", "tx"]]
    ];
    var typed = [
      [["\tmux.", "tx"], ["HandleFunc", "fn"], ["(", "tx"], ['"GET /api/eta"', "str"], [", etaForStop(tr))", "tx"]],
      [["", "tx"]],
      [["func", "kw"], [" ", "tx"], ["etaForStop", "fn"], ["(tr *tracker.", "tx"], ["Tracker", "ty"], [") http.", "tx"], ["HandlerFunc", "ty"], [" {", "tx"]],
      [["\t", "tx"], ["return", "kw"], [" ", "tx"], ["func", "kw"], ["(w http.", "tx"], ["ResponseWriter", "ty"], [", r *http.", "tx"], ["Request", "ty"], [") {", "tx"]],
      [["\t\tstop := r.URL.", "tx"], ["Query", "fn"], ["().", "tx"], ["Get", "fn"], ["(", "tx"], ['"stop"', "str"], [")", "tx"]],
      [["\t\tjeeps := tr.", "tx"], ["Near", "fn"], ["(stop, ", "tx"], ["2000", "str"], [") ", "tx"], ["// meters", "cm"]],
      [["\t\tjson.", "tx"], ["NewEncoder", "fn"], ["(w).", "tx"], ["Encode", "fn"], ["(eta.", "tx"], ["Rank", "fn"], ["(jeeps, stop))", "tx"]],
      [["\t}", "tx"]],
      [["}", "tx"]]
    ];

    function expand(x) { return x.replace(/\t/g, "    "); }
    var typedTotal = typed.reduce(function (a, l) { return a + l.reduce(function (b, s) { return b + expand(s[0]).length; }, 0); }, 0);

    var treeRows = [
      ["▾ .devcontainer", 0, ""], ["devcontainer.json", 1, ""], ["▾ cmd/server", 0, ""], ["main.go", 1, "M"],
      ["▾ internal", 0, ""], ["eta/rank.go", 1, ""], ["eta/rank_test.go", 1, ""], ["tracker/tracker.go", 1, ""], ["▸ data", 0, ""], ["go.mod", 0, ""], ["README.md", 0, ""]
    ];
    var agentAll = [
      [0.02, { kind: "user", text: "Add GET /api/eta that ranks jeeps heading to a stop. Reuse tracker.Near." }],
      [0.1, { kind: "tool", tool: "Read", arg: "cmd/server/main.go", out: "24 lines", ok: true }],
      [0.17, { kind: "tool", tool: "Read", arg: "internal/eta/rank.go", out: "func Rank(js []Jeep, stop string) []ETA", ok: true }],
      [0.26, { kind: "tool", tool: "Edit", arg: "cmd/server/main.go", out: "", ok: false }],
      [0.74, { kind: "tool", tool: "Bash", arg: "go test ./...", out: "", ok: false }],
      [0.86, { kind: "agent", text: "Added etaForStop and routed GET /api/eta. Tests pass. Start the server to try it." }]
    ];
    var termAll = [
      [0.02, "$ go run ./cmd/server", "#E7ECF2"],
      [0.1, "2026/11/18 09:41:02 tracker: loaded routes.geojson", "#B3BDCA"],
      [0.14, "2026/11/18 09:41:02 listening on :3000", "#B3BDCA"],
      [0.22, "[webforge] port 3000 → https://3000-para-po.ws.your.host (private)", "#B3BDCA"],
      [0.42, "09:41:05 GET /api/eta?stop=bulakan 200 4.1ms", "#95A1B0"],
      [0.62, "09:41:09 GET /api/jeeps 200 2.7ms", "#95A1B0"],
      [0.82, "09:41:13 GET /api/eta?stop=bulakan 200 3.8ms", "#95A1B0"]
    ];

    function esc(s) {
      return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
    }

    function compute() {
      var t = demo.t;
      var ch = Math.floor(t / L);
      var p = (t % L) / L;
      var clamp = function (x) { return Math.max(0, Math.min(1, x)); };
      var codeP = ch === 0 ? clamp((p - 0.28) / 0.42) : 1;
      var budget = Math.floor(codeP * typedTotal);

      var codeLines = fixed.map(function (l, i) {
        return { n: i + 1, caret: false, segs: l.map(function (s) { return { t: expand(s[0]), c: C[s[1]] }; }) };
      });
      var caretSet = false, caretLine = 6;
      typed.forEach(function (l, i) {
        if (budget <= 0 && caretSet) return;
        if (codeP <= 0) return;
        var segs = [];
        for (var j = 0; j < l.length; j++) {
          var tx = expand(l[j][0]);
          if (budget <= 0) break;
          var cut = tx.slice(0, budget);
          budget -= cut.length;
          segs.push({ t: cut, c: C[l[j][1]] });
        }
        var len = l.reduce(function (b, s) { return b + expand(s[0]).length; }, 0);
        var shown = segs.reduce(function (b, s) { return b + s.t.length; }, 0);
        var caret = !caretSet && (shown < len || budget <= 0) && codeP < 1;
        if (caret) { caretSet = true; caretLine = fixed.length + i + 1; }
        codeLines.push({ n: fixed.length + i + 1, caret: caret, segs: segs, active: true });
      });
      var addedNow = codeLines.length - fixed.length;

      var agentLog = agentAll.filter(function (x) { return ch !== 0 || p >= x[0]; }).map(function (x) {
        var m = x[1];
        if (m.kind === "tool") {
          if (m.tool === "Edit") m.out = codeP >= 1 ? "+9 −0" : "writing…";
          if (m.tool === "Bash") m.out = p >= 0.8 ? "ok  para-po/internal/eta  0.41s" : "running…";
          m.ok = m.tool === "Edit" ? codeP >= 1 : (m.tool === "Bash" ? p >= 0.8 : true);
        }
        return m;
      });
      var working = ch === 0 && p < 0.86;
      var termLines = termAll.filter(function (x) { return p >= x[0]; });
      var up = p >= 0.3;
      var tick = Math.floor(p * 4);
      var etas = [
        { route: "J2 · via Capitol", seats: "2 seats free", min: Math.max(1, 4 - tick) + " min" },
        { route: "J1 · via Capitol", seats: "6 seats free", min: Math.max(1, 9 - tick) + " min" },
        { route: "J3 · at terminal", seats: "Full", min: Math.max(1, 17 - tick) + " min" }
      ];
      var jx = 6 + clamp((p - 0.3) / 0.7) * 80;
      var route = [[30, 250], [120, 205], [200, 190], [280, 120], [370, 60]];
      var segLens = [];
      var totalLen = 0;
      for (var i = 0; i < route.length - 1; i++) {
        var d = Math.hypot(route[i + 1][0] - route[i][0], route[i + 1][1] - route[i][1]);
        segLens.push(d); totalLen += d;
      }
      function along(u) {
        var dist = clamp(u) * totalLen;
        for (var i = 0; i < segLens.length; i++) {
          if (dist <= segLens[i] || i === segLens.length - 1) {
            var k = segLens[i] ? Math.min(1, dist / segLens[i]) : 0;
            return [route[i][0] + (route[i + 1][0] - route[i][0]) * k, route[i][1] + (route[i + 1][1] - route[i][1]) * k];
          }
          dist -= segLens[i];
        }
        return route[route.length - 1];
      }
      var pj1 = along(0.15 + clamp((p - 0.3) / 0.7) * 0.5);
      var pj2 = along(0.55 + clamp((p - 0.3) / 0.7) * 0.35);

      var c1 = p >= 0.1, c2 = p >= 0.25;
      var checks = [];
      if (c1) checks.push({ name: "webforge / prebuild", note: "Image cached" });
      if (c2) checks.push({ name: "webforge / preview", note: "Twin ready" });
      var clicked = p >= 0.45;
      var mv = clamp((p - 0.25) / 0.2);
      var k = clamp((p - 0.5) / 0.15);

      var titles = [
        { wsName: "para-po", branch: "feat/eta", status: "Running", url: "webforge.your.host/ws/para-po" },
        { wsName: "para-po", branch: "feat/eta", status: "Running", url: "3000-para-po.ws.your.host" },
        { wsName: "para-po", branch: "pull/42", status: "Twin running", url: "git.your.host/kuya-carlo/para-po/pulls/42" }
      ][ch];

      return {
        ch: ch, p: p, codeP: codeP, codeLines: codeLines, addedNow: addedNow, caretLine: caretLine,
        crumb: codeP > 0 ? "etaForStop" : "main",
        diffStat: addedNow > 0 ? "+" + addedNow + " −0" : "no changes",
        agentWord: working ? "working" : "done",
        agentWorking: working,
        agentLog: agentLog,
        termLines: termLines, up: up, etas: etas, jx: jx, pj1: pj1, pj2: pj2,
        ago: (2 + (tick % 4)) + " s ago",
        checks: checks, showTwinBtn: c2, clicked: clicked, mv: mv, k: k,
        joined: p >= 0.75,
        titles: titles
      };
    }

    function codeChapterHTML(s) {
      var lines = s.codeLines.map(function (ln) {
        var segs = ln.segs.map(function (sg) {
          return '<span style="color:' + sg.c + '">' + esc(sg.t) + "</span>";
        }).join("");
        var caret = ln.caret ? '<span class="inline-block h-[0.9375rem] w-0.5 bg-accent align-[-0.1875rem]"></span>' : "";
        return '<div class="flex gap-3 whitespace-pre pr-3' + (ln.active ? " bg-[rgba(61,214,140,0.08)]" : "") + '">' +
          '<span class="' + (ln.active ? "bg-[#34C98A]" : "") + ' w-[0.1875rem] flex-none"></span>' +
          '<span class="w-[1.375rem] flex-none text-right text-[#6B7380]" aria-hidden="true">' + ln.n + "</span>" +
          "<span>" + segs + caret + "</span></div>";
      }).join("");
      var tree = treeRows.map(function (r, i) {
        var isMain = r[0] === "main.go";
        var badgeText = isMain ? (s.addedNow > 0 ? "M" : "") : r[2];
        var badge = badgeText ? '<span class="flex-none text-base font-semibold text-text-2">' + badgeText + "</span>" : "";
        return '<div class="flex justify-between gap-1.5 py-0.5 pr-3 text-base' + (isMain ? " bg-surface-hover text-text" : "") + '" style="padding-left:' + ((14 + r[1] * 14) / 16) + 'rem;padding-right:0.75rem">' +
          '<span class="min-w-0 overflow-hidden text-ellipsis whitespace-nowrap">' + esc(r[0]) + "</span>" + badge + "</div>";
      }).join("");
      var log = s.agentLog.map(function (m) {
        if (m.kind === "user") {
          return '<div class="max-w-[88%] self-end rounded-[0.625rem_0.625rem_0.125rem_0.625rem] bg-surface-hover px-2.5 py-2 leading-[1.5] text-text">' + esc(m.text) + "</div>";
        }
        if (m.kind === "tool") {
          var dotColor = m.ok ? "#34C98A" : "#8EC2FF";
          var outColor = m.ok ? "#95A1B0" : "#8EC2FF";
          return '<div class="flex flex-col gap-0.5 rounded-lg border border-[#1C2430] bg-surface px-2.5 py-[0.4375rem] font-mono text-base">' +
            '<span class="flex items-baseline gap-2"><span class="flex-none" style="color:' + dotColor + '">●</span>' +
            '<span class="text-text">' + esc(m.tool) + '</span><span class="min-w-0 overflow-hidden text-ellipsis whitespace-nowrap text-text-3">' + esc(m.arg) + "</span></span>" +
            '<span class="pl-4" style="color:' + outColor + '">' + esc(m.out) + "</span></div>";
        }
        return '<div class="leading-[1.55] text-text-2">' + esc(m.text) + "</div>";
      }).join("");
      var dotBg = s.agentWorking ? "#8EC2FF" : "#34C98A";
      return '<div class="flex min-h-0 flex-1 flex-col">' +
        '<div class="flex min-h-0 flex-1">' +
        '<div class="flex w-[2.75rem] flex-none flex-col items-center gap-1.5 border-r border-[#1C2430] bg-[#0A0D12] pt-2.5" aria-hidden="true">' +
        '<span class="flex h-8 w-8 items-center justify-center rounded-[0.4375rem] bg-surface-hover"><svg class="h-[1em] w-[1em]" viewBox="0 0 24 24" fill="none" stroke="#E7ECF2" stroke-width="1.5"><path d="M4 4h10l6 6v10H4z"></path></svg></span>' +
        '<span class="flex h-8 w-8 items-center justify-center"><svg class="h-[1em] w-[1em]" viewBox="0 0 24 24" fill="none" stroke="#95A1B0" stroke-width="1.5"><circle cx="11" cy="11" r="7"></circle><path d="M20 20l-3.5-3.5"></path></svg></span>' +
        '<span class="relative flex h-8 w-8 items-center justify-center"><svg class="h-[1em] w-[1em]" viewBox="0 0 24 24" fill="none" stroke="#95A1B0" stroke-width="1.5"><circle cx="6" cy="5" r="2"></circle><circle cx="6" cy="19" r="2"></circle><circle cx="18" cy="8" r="2"></circle><path d="M6 7v10M18 10c0 4-6 3-12 7"></path></svg><span class="absolute bottom-0.5 right-0.5 flex h-[0.875rem] min-w-[0.875rem] items-center justify-center rounded-[0.4375rem] bg-accent text-[1rem] leading-none font-bold text-on-accent">' + (s.addedNow > 0 ? 1 : 0) + "</span></span>" +
        '<span class="flex h-8 w-8 items-center justify-center"><svg class="h-[1em] w-[1em]" viewBox="0 0 24 24" fill="none" stroke="#95A1B0" stroke-width="1.5"><rect x="3" y="4" width="18" height="14" rx="2"></rect><path d="M8 21h8"></path></svg></span>' +
        "</div>" +
        '<div class="flex w-[12.25rem] flex-none flex-col overflow-hidden border-r border-[#1C2430] bg-[#0E131A] py-2 text-base text-text-2">' +
        '<span class="px-3.5 pb-2 pt-1 text-base text-text-3">Explorer · para-po</span>' + tree + "</div>" +
        '<div class="flex min-w-0 flex-1 flex-col">' +
        '<div class="flex border-b border-[#1C2430] bg-[#0A0D12] text-base">' +
        '<span class="flex items-center gap-2 border-t-2 border-accent bg-raised px-3.5 py-2 text-text"><span class="font-mono text-building">GO</span>main.go<span class="text-text-2">M</span></span>' +
        '<span class="flex items-center gap-2 px-3.5 py-2 text-text-3"><span class="font-mono text-building">GO</span>tracker.go</span>' +
        "</div>" +
        '<div class="border-b border-[#1C2430] px-4 py-[0.3125rem] text-base text-text-3">cmd › server › main.go › <span class="text-text-2">' + esc(s.crumb) + "</span></div>" +
        '<div class="flex-1 overflow-hidden py-2 font-mono text-base leading-[1.75]">' + lines + "</div>" +
        "</div>" +
        '<div class="flex w-[21.25rem] min-w-0 flex-none flex-col border-l border-border bg-[#0C1117]">' +
        '<div class="flex items-center border-b border-[#1C2430] text-base">' +
        '<span class="flex items-center gap-1.5 border-b-2 border-accent px-3 py-[0.5625rem] text-text"><span class="h-1.5 w-1.5 rounded-full" style="background:' + dotBg + '"></span>Claude Code · ' + s.agentWord + "</span>" +
        '<span class="flex items-center gap-1.5 px-3 py-[0.5625rem] text-text-3"><span class="h-1.5 w-1.5 rounded-full bg-[#6B7380]"></span>Codex · idle</span>' +
        '<span class="ml-auto px-3 text-text-3" aria-hidden="true">+</span></div>' +
        '<div class="flex flex-1 flex-col gap-2 overflow-hidden p-3 text-base">' + log + "</div>" +
        '<div class="mx-3 mb-3 flex justify-between gap-2 rounded-lg border border-border-strong px-2.5 py-[0.5625rem] text-base text-text-3"><span>Ask the agent…</span><span class="font-mono">runs in this workspace</span></div>' +
        "</div>" +
        "</div>" +
        '<div class="flex flex-wrap gap-x-4 gap-y-1 border-t border-border bg-[#0F1A2B] px-3 py-1 font-mono text-base text-[#C9DBF2]">' +
        '<span class="text-text-2">⎇ feat/eta</span><span>WebForge: para-po · 4 vCPU · 8 GB</span><span>' + esc(s.diffStat) + '</span><span class="ml-auto">Ln ' + s.caretLine + ", Col 4</span><span>Go 1.23.4</span><span>gopls ✓</span>" +
        "</div>" +
        "</div></div>";
    }

    function runChapterHTML(s) {
      var term = s.termLines.map(function (tl) {
        return '<span style="color:' + tl[2] + '">' + esc(tl[1]) + "</span>";
      }).join("");
      var preview;
      if (!s.up) {
        preview = '<div class="flex flex-1 items-center justify-center text-base text-text-3">Waiting for port 3000…</div>';
      } else {
        var etas = s.etas.map(function (e) {
          return '<div class="flex items-center gap-2 border-t border-[#EEEAE0] py-2">' +
            '<span class="min-w-0 flex-1"><span class="block font-semibold">' + esc(e.route) + '</span><span class="text-[#5A606B]">' + esc(e.seats) + "</span></span>" +
            '<span class="font-mono font-semibold text-[#9A3412]">' + esc(e.min) + "</span></div>";
        }).join("");
        preview = '<div class="flex min-h-0 flex-1 flex-col bg-white text-base text-[#1C1F24]">' +
          '<div class="flex items-center gap-3 border-b border-[#E4DFD3] px-3.5 py-2">' +
          '<span class="font-display font-semibold">Para Po!</span>' +
          '<span class="min-w-0 flex-1 truncate rounded-lg bg-[#F2F0EA] px-2.5 py-1.5 text-[#5A606B]">Malolos Crossing → Bulakan</span>' +
          '<span class="text-[#5A606B]">Routes</span><span class="text-[#5A606B]">Report</span></div>' +
          '<div class="flex min-h-0 flex-1">' +
          '<svg viewBox="0 0 400 300" preserveAspectRatio="xMidYMid slice" class="block h-full min-w-0 flex-1 bg-[#F2F0EA]" role="img" aria-label="Map of the Malolos to Bulakan route with two jeeps">' +
          '<g stroke="#FFFFFF" stroke-width="10" fill="none" stroke-linecap="round"><path d="M0 70H400"></path><path d="M0 180H400"></path><path d="M90 0V300"></path><path d="M240 0V300"></path><path d="M330 0L400 120"></path></g>' +
          '<g stroke="#E4DFD3" stroke-width="2" fill="none"><path d="M0 130H400"></path><path d="M0 250H400"></path><path d="M160 0V300"></path><path d="M310 0V300"></path></g>' +
          '<path d="M30 250 L120 205 L200 190 L280 120 L370 60" fill="none" stroke="#C2410C" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"></path>' +
          '<circle cx="30" cy="250" r="7" fill="#FFFFFF" stroke="#1C1F24" stroke-width="3"></circle>' +
          '<circle cx="200" cy="190" r="7" fill="#FFFFFF" stroke="#1C1F24" stroke-width="3"></circle>' +
          '<circle cx="370" cy="60" r="9" fill="#C2410C" stroke="#FFFFFF" stroke-width="3"></circle>' +
          '<text x="44" y="268" font-size="13" fill="#1C1F24" font-family="Inter, sans-serif">Malolos Crossing</text>' +
          '<text x="210" y="212" font-size="13" fill="#1C1F24" font-family="Inter, sans-serif">Capitol</text>' +
          '<text x="300" y="42" font-size="13" fill="#1C1F24" font-family="Inter, sans-serif" font-weight="600">Bulakan</text>' +
          '<g transform="translate(' + (s.pj1[0] - 11).toFixed(1) + "," + (s.pj1[1] - 8).toFixed(1) + ')"><rect width="22" height="16" rx="4" fill="#1C1F24"></rect><text x="11" y="11.5" font-size="10" fill="#FFFFFF" font-family="Inter, sans-serif" text-anchor="middle">J1</text></g>' +
          '<g transform="translate(' + (s.pj2[0] - 11).toFixed(1) + "," + (s.pj2[1] - 8).toFixed(1) + ')"><rect width="22" height="16" rx="4" fill="#1C1F24"></rect><text x="11" y="11.5" font-size="10" fill="#FFFFFF" font-family="Inter, sans-serif" text-anchor="middle">J2</text></g>' +
          "</svg>" +
          '<div class="flex w-[13rem] flex-none flex-col gap-2 overflow-hidden border-l border-[#E4DFD3] p-3">' +
          '<div class="flex flex-col gap-0.5"><strong>Bulakan stop</strong><span class="text-[#5A606B]">Arriving from Malolos · updated ' + esc(s.ago) + "</span></div>" +
          etas +
          '<span class="mt-auto text-[#5A606B]">Positions shared by riders on board.</span></div>' +
          "</div></div>";
      }
      return '<div class="flex min-h-0 flex-1 flex-wrap">' +
        '<div class="flex min-w-0 flex-[1_1_23.75rem] flex-col border-r border-[#1C2430] bg-[#080B10]">' +
        '<div class="border-b border-[#1C2430] px-4 py-2 text-base text-text-2">Terminal</div>' +
        '<div class="flex flex-col p-3.5 font-mono text-base leading-[1.9]">' + term + '<span class="text-text-2">▍</span></div>' +
        "</div>" +
        '<div class="flex min-w-0 flex-[1_1_26.25rem] flex-col bg-surface">' +
        '<div class="flex items-center gap-2 border-b border-border px-3 py-2">' +
        '<svg class="h-[0.875em] w-[0.875em]" viewBox="0 0 24 24" fill="none" stroke="#5EE0A0" stroke-width="1.5" stroke-linecap="round" aria-hidden="true"><rect x="5" y="11" width="14" height="10" rx="2"></rect><path d="M8 11V8a4 4 0 0 1 8 0v3"></path></svg>' +
        '<span class="min-w-0 flex-1 truncate rounded-md bg-bg px-2.5 py-1.5 font-mono text-base text-text-2">3000-para-po.ws.your.host/stop/bulakan</span>' +
        '<span class="rounded border border-border-strong px-1.5 py-0.5 text-base text-text-2">Private</span></div>' +
        preview +
        "</div></div>";
    }

    function reviewChapterHTML(s) {
      var checks = s.checks.map(function (ck) {
        return '<div class="flex items-center gap-2.5 border-t border-[#1C2430] px-3.5 py-3 text-base">' +
          '<span class="flex h-5 w-5 flex-none items-center justify-center rounded-full bg-running-bg text-base text-running">✓</span>' +
          '<span class="min-w-0 flex-1 font-mono">' + esc(ck.name) + '</span><span class="text-text-3">' + esc(ck.note) + "</span></div>";
      }).join("");
      var twinBtn = "";
      if (s.showTwinBtn) {
        var btnStyle = s.clicked
          ? "background:#2F7FE8;color:#04101F;transform:scale(.96)"
          : "background:#4C9AFF;color:#04101F";
        twinBtn = '<div class="flex justify-end border-t border-[#1C2430] px-3.5 py-3"><span class="inline-flex min-h-[2.75rem] items-center rounded-lg px-3.5 text-base font-semibold transition-all" style="' + btnStyle + '">Open live twin</span></div>';
      }
      var cursorOpacity = (s.p < 0.08 || s.k >= 1) ? 0 : 1;
      var twinOpacity = s.k.toFixed(2);
      var twinTx = ((1 - s.k) * 2.5).toFixed(2);
      var joined = s.joined
        ? '<div class="flex items-center gap-2.5 text-base text-text-2"><span class="flex h-7 w-7 items-center justify-center rounded-full bg-building-bg text-base font-semibold text-building">SG</span>Reviewer opened the twin. Approve when ready.</div>'
        : "";
      return '<div class="flex min-h-0 flex-1 flex-wrap overflow-hidden">' +
        '<div class="relative flex min-w-0 flex-[1_1_27.5rem] flex-col gap-3.5 p-[1.375rem]">' +
        '<span class="text-base text-text-3">kuya-carlo / para-po · Pull requests</span>' +
        '<div class="flex flex-wrap items-center gap-2.5"><span class="text-xl font-semibold">Add live ETA endpoint</span><span class="text-text-3">#42</span></div>' +
        '<div class="flex flex-wrap items-center gap-2 text-base text-text-2"><span class="rounded-full bg-running-bg px-2.5 py-0.5 text-base font-medium text-running">Open</span>' +
        '<span><span class="font-medium text-text">kuya-carlo</span> wants to merge 1 commit into <code class="rounded bg-surface-hover px-1.5 py-0.5 font-mono">main</code> from <code class="rounded bg-surface-hover px-1.5 py-0.5 font-mono">feat/eta</code></span></div>' +
        '<div class="flex gap-0.5 overflow-x-auto border-b border-border text-base">' +
        '<span class="whitespace-nowrap border-b-2 border-accent px-3 py-2 text-text">Conversation <span class="text-text-3">2</span></span>' +
        '<span class="whitespace-nowrap px-3 py-2 text-text-3">Commits 1</span>' +
        '<span class="whitespace-nowrap px-3 py-2 text-text-3">Checks 2</span>' +
        '<span class="whitespace-nowrap px-3 py-2 text-text-3">Files changed 1 <span class="text-running">+9</span></span></div>' +
        '<div class="overflow-hidden rounded-xl border border-border bg-surface">' +
        '<div class="border-b border-border px-3.5 py-2.5 text-base font-semibold">Checks</div>' +
        checks + twinBtn + "</div>" +
        '<svg class="pointer-events-none absolute transition-[left,top]" style="left:' + (78 - s.mv * 14).toFixed(1) + "%;top:" + (92 - s.mv * 17).toFixed(1) + "%;opacity:" + cursorOpacity + '" width="1.375em" height="1.375em" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 3l14 8-6 2-2 6z" fill="#E7ECF2" stroke="#0C1017" stroke-width="1.5" stroke-linejoin="round"></path></svg>' +
        "</div>" +
        '<div class="flex min-w-0 flex-[1_1_20rem] flex-col gap-3.5 border-l border-border bg-surface p-[1.375rem] transition-none" style="opacity:' + twinOpacity + ";transform:translateX(" + twinTx + 'rem)">' +
        '<div class="flex flex-col gap-1"><span class="font-semibold">Live twin · pr-42</span><span class="text-base text-text-3">Same image, same config, started from the prebuild.</span></div>' +
        '<div class="overflow-hidden rounded-lg border border-border">' +
        '<div class="border-b border-border bg-bg px-2.5 py-1.5 font-mono text-base text-text-2">3000-pr-42.ws.your.host</div>' +
        '<div class="flex flex-col gap-2 bg-[#F7F5F0] p-3.5 text-[#1C1F24]">' +
        '<span class="font-display font-semibold">Para Po!</span>' +
        '<div class="flex justify-between rounded-lg border border-[#E4DFD3] bg-white px-2.5 py-2 text-base"><span>Malolos – Bulakan</span><span class="font-mono font-semibold text-[#9A3412]">4 min</span></div>' +
        '<div class="flex justify-between rounded-lg border border-[#E4DFD3] bg-white px-2.5 py-2 text-base"><span>Malolos – Hagonoy</span><span class="font-mono font-semibold text-[#9A3412]">9 min</span></div>' +
        "</div></div>" + joined + "</div></div>";
    }

    function stageHTML(s) {
      if (s.ch === 0) return codeChapterHTML(s);
      if (s.ch === 1) return runChapterHTML(s);
      return reviewChapterHTML(s);
    }

    function render() {
      var s = compute();
      var tabs = chapterMeta.map(function (m, i) {
        var sel = i === s.ch;
        var pct = sel ? Math.round(s.p * 100) : (i < s.ch ? 100 : 0);
        return '<button role="tab" aria-selected="' + (sel ? "true" : "false") + '" data-ch="' + i + '" class="flex cursor-pointer flex-col gap-1.5 rounded-[0.875rem] border p-4 text-left font-inherit ' +
          (sel ? "border-accent bg-surface" : "border-border bg-transparent") + '" style="min-height:8.25rem">' +
          '<span class="text-base font-semibold text-text">' + esc(m.title) + '</span>' +
          '<span class="text-base leading-[1.5] text-text-3">' + esc(m.blurb) + '</span>' +
          '<span class="mt-auto block h-[0.1875rem] overflow-hidden rounded-[0.125rem] bg-border"><span class="block h-[0.1875rem] bg-text-2" style="width:' + pct + '%"></span></span>' +
          "</button>";
      }).join("");
      demoTabs.innerHTML = tabs;
      demoTabs.querySelectorAll("[data-ch]").forEach(function (b) {
        b.addEventListener("click", function () {
          demo.t = parseInt(b.getAttribute("data-ch"), 10) * L;
          render();
        });
      });

      playBtn.setAttribute("aria-label", demo.playing ? "Pause demo" : "Play demo");
      playBtn.innerHTML = demo.playing
        ? '<svg class="h-[1em] w-[1em]" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="6" y="5" width="4" height="14" rx="1"></rect><rect x="14" y="5" width="4" height="14" rx="1"></rect></svg>'
        : '<svg class="h-[1em] w-[1em]" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M8 5v14l11-7z"></path></svg>';

      bar.innerHTML =
        '<span class="flex gap-1.5" aria-hidden="true"><span class="h-2.5 w-2.5 rounded-full bg-border-strong"></span><span class="h-2.5 w-2.5 rounded-full bg-border-strong"></span><span class="h-2.5 w-2.5 rounded-full bg-border-strong"></span></span>' +
        '<span class="font-semibold">' + esc(s.titles.wsName) + '</span>' +
        '<span class="font-mono text-text-3">' + esc(s.titles.branch) + '</span>' +
        '<span class="inline-flex items-center gap-1.5 rounded-full bg-running-bg px-2 py-0.5 text-base text-running"><span class="h-1.5 w-1.5 rounded-full bg-[#34C98A]"></span>' + esc(s.titles.status) + "</span>" +
        '<span class="ml-auto min-w-0 font-mono text-text-3 [overflow-wrap:anywhere]">' + esc(s.titles.url) + "</span>";

      stage.innerHTML = stageHTML(s);
    }

    playBtn.addEventListener("click", function () {
      demo.playing = !demo.playing;
      render();
    });

    setInterval(function () {
      if (demo.playing) {
        demo.t = (demo.t + 1) % MAX;
        render();
      }
    }, 80);
    render();
  }

  // Install command popover copy button.
  var installCopy = document.getElementById("install-copy");
  if (installCopy) {
    installCopy.addEventListener("click", function () {
      var text = "curl -fsSL [INSTALL URL] | sh";
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () { installCopy.textContent = "Copied"; });
      } else {
        installCopy.textContent = "Copied";
      }
      setTimeout(function () { installCopy.textContent = "Copy"; }, 2000);
    });
  }
})();
