"use strict";

const NATIVE_APP_ID = "dev.mixtape.app";

const els = {
  statusPill: document.getElementById("status-pill"),
  statusText: document.getElementById("status-text"),
  siteDomain: document.getElementById("site-domain"),
  cookieCount: document.getElementById("cookie-count"),
  message: document.getElementById("message"),
  syncBtn: document.getElementById("sync-btn"),
  reportBtn: document.getElementById("report-btn"),
  hubBtn: document.getElementById("hub-btn"),
  foot: document.getElementById("foot"),
  hubMeta: document.getElementById("hub-meta"),
};

let activeTab = null;
let activeHost = null;
let tabCookies = [];
let hubActionUrl = null;

function setPill(tone, label) {
  els.statusPill.className = "pill pill-" + tone;
  els.statusText.textContent = label;
}

function setMessage(text, style = "") {
  els.message.textContent = text;
  els.message.className = "message" + (style ? " " + style : "");
}

function hideButtons() {
  els.syncBtn.hidden = true;
  els.reportBtn.hidden = true;
  els.hubBtn.hidden = true;
}

function showHubButton(label, url) {
  hubActionUrl = url;
  els.hubBtn.textContent = label;
  els.hubBtn.hidden = !url;
}

async function sendNative(payload) {
  return browser.runtime.sendNativeMessage(NATIVE_APP_ID, payload);
}

async function readTabCookies(tab) {
  const byKey = new Map();
  const storeOpt = tab.cookieStoreId ? { storeId: tab.cookieStoreId } : {};

  try {
    const forUrl = await browser.cookies.getAll({ url: tab.url, ...storeOpt });
    for (const c of forUrl || []) {
      byKey.set(`${c.domain}\0${c.name}\0${c.path}`, c);
    }
  } catch (_) {
    // Ignore and fall back to domain query below.
  }

  try {
    const parsed = new URL(tab.url);
    const forHost = await browser.cookies.getAll({ domain: parsed.hostname, ...storeOpt });
    for (const c of forHost || []) {
      byKey.set(`${c.domain}\0${c.name}\0${c.path}`, c);
    }
  } catch (_) {
    // Ignore if domain query is denied.
  }

  return Array.from(byKey.values()).map((c) => ({
    domain: c.domain,
    name: c.name,
    value: c.value,
    path: c.path || "/",
    hostOnly: Boolean(c.hostOnly),
    secure: Boolean(c.secure),
    httpOnly: Boolean(c.httpOnly),
    sameSite: c.sameSite || "unspecified",
    expirationDate: typeof c.expirationDate === "number" ? c.expirationDate : null,
  }));
}

async function loadState() {
  hideButtons();
  setPill("neutral", "Checking");

  const tabs = await browser.tabs.query({ active: true, currentWindow: true });
  activeTab = tabs && tabs[0] ? tabs[0] : null;

  if (!activeTab || !activeTab.url) {
    els.siteDomain.textContent = "No active tab";
    els.cookieCount.textContent = "0";
    setPill("neutral", "Idle");
    setMessage("Open a website in Safari to sync its cookies.");
    return;
  }

  let parsedUrl;
  try {
    parsedUrl = new URL(activeTab.url);
  } catch (_) {
    parsedUrl = null;
  }

  if (!parsedUrl || (parsedUrl.protocol !== "http:" && parsedUrl.protocol !== "https:")) {
    els.siteDomain.textContent = "Not a website";
    els.cookieCount.textContent = "—";
    setPill("neutral", "Idle");
    setMessage("Navigate to a website in Safari to sync its cookies to Mixtape.");
    return;
  }

  activeHost = parsedUrl.hostname.toLowerCase();
  els.siteDomain.textContent = activeHost;

  tabCookies = await readTabCookies(activeTab);
  els.cookieCount.textContent =
    tabCookies.length === 1 ? "1 cookie" : `${tabCookies.length} cookies`;

  let status;
  try {
    status = await sendNative({ action: "status", host: activeHost });
  } catch (err) {
    setPill("problem", "Unavailable");
    setMessage("Could not reach the Mixtape app. Open Mixtape once and try again.", "is-problem");
    return;
  }

  if (!status || !status.paired) {
    setPill("waiting", "Not paired");
    setMessage(
      (status && status.error) ||
        "Open the Mixtape app to pair this iPhone with your hub first."
    );
    return;
  }

  if (status.hub) {
    els.foot.hidden = false;
    els.hubMeta.textContent = status.machine
      ? `${status.machine} · ${status.hub}`
      : status.hub;
  }

  if (!status.ok) {
    setPill("problem", "Offline");
    setMessage(status.error || "Could not reach your Mixtape hub.", "is-problem");
    showHubButton("Open Hub", status.cookiesUrl || status.hub);
    return;
  }

  if (!status.enabled) {
    setPill("waiting", "Cookies off");
    setMessage("Cookie sync is off on your hub. Turn it on in Settings → Cookies.");
    showHubButton("Open Hub Settings", status.settingsUrl);
    return;
  }

  if (!status.isSource) {
    setPill("waiting", "Allow source");
    setMessage("Set this iPhone's role to Source on your hub's Cookies page first.");
    showHubButton("Open Cookies on Hub", status.cookiesUrl);
    return;
  }

  const domain = status.siteDomain || activeHost;
  els.siteDomain.textContent = domain;

  switch (status.domainStatus) {
    case "hardBlocked":
      setPill("neutral", "Protected");
      setMessage("Your Mixtape hub's own cookies are always protected and never synced.");
      break;
    case "invalid":
      setPill("neutral", "Unsupported");
      setMessage("Local addresses and IP literals cannot sync cookies.");
      break;
    case "revoked":
      setPill("waiting", "Revoked");
      setMessage(`${domain} is revoked on your hub. Allow it on the Cookies page to sync.`);
      showHubButton("Open Cookies on Hub", status.cookiesUrl);
      break;
    case "notSynced":
      setPill("waiting", "Not kept");
      setMessage(
        `${domain} isn't kept on your hub yet. Add it to your hub's Cookies list, tap Keep, then come back and sync.`
      );
      els.reportBtn.hidden = false;
      showHubButton("Open Cookies on Hub", status.cookiesUrl);
      break;
    case "kept":
    default:
      setPill("live", "Kept");
      if (tabCookies.length === 0) {
        setMessage(
          `No cookies visible for ${domain}. Make sure Safari allows Mixtape on this site and you're signed in.`
        );
      } else {
        setMessage(`Ready to send ${domain}'s cookies to your Mixtape hub.`);
      }
      els.syncBtn.textContent = `Sync ${domain} to Mixtape`;
      els.syncBtn.hidden = false;
      els.syncBtn.disabled = tabCookies.length === 0;
      showHubButton("Open Cookies on Hub", status.cookiesUrl);
      break;
  }
}

els.syncBtn.addEventListener("click", async () => {
  if (!activeHost || !activeTab) return;
  els.syncBtn.disabled = true;
  els.syncBtn.textContent = "Syncing…";
  setPill("waiting", "Syncing");

  try {
    // Re-read fresh cookies right at tap time in case sign-in just completed.
    tabCookies = await readTabCookies(activeTab);
    els.cookieCount.textContent =
      tabCookies.length === 1 ? "1 cookie" : `${tabCookies.length} cookies`;

    const res = await sendNative({
      action: "sync",
      host: activeHost,
      cookies: tabCookies,
    });

    if (res && res.ok) {
      const n = typeof res.accepted === "number" ? res.accepted : 0;
      setPill("live", "Synced");
      if (res.message) {
        setMessage(res.message, "is-ok");
      } else {
        const noun = n === 1 ? "cookie" : "cookies";
        setMessage(`Synced ${n} ${noun} for ${res.domain || activeHost} to your hub.`, "is-ok");
      }
      els.syncBtn.textContent = `Sync ${res.domain || activeHost} again`;
      els.syncBtn.disabled = false;
    } else {
      setPill("problem", "Not synced");
      setMessage(
        (res && res.error) || "Could not sync cookies for this site.",
        "is-problem"
      );
      if (res && res.cookiesUrl) {
        showHubButton("Open Cookies on Hub", res.cookiesUrl);
      } else if (res && res.settingsUrl) {
        showHubButton("Open Hub Settings", res.settingsUrl);
      }
      els.syncBtn.textContent = `Sync ${activeHost} to Mixtape`;
      els.syncBtn.disabled = false;
    }
  } catch (_) {
    setPill("problem", "Error");
    setMessage("Failed to communicate with the Mixtape app.", "is-problem");
    els.syncBtn.textContent = `Sync ${activeHost} to Mixtape`;
    els.syncBtn.disabled = false;
  }
});

els.reportBtn.addEventListener("click", async () => {
  if (!activeHost) return;
  els.reportBtn.disabled = true;
  els.reportBtn.textContent = "Adding…";

  try {
    const res = await sendNative({
      action: "reportSeen",
      host: activeHost,
      cookieCount: tabCookies.length,
    });
    if (res && res.ok) {
      setPill("live", "Added");
      setMessage(
        `Added ${res.domain || activeHost} to your hub's Cookies list (no cookie values sent). Tap Open Cookies to keep it.`,
        "is-ok"
      );
      els.reportBtn.hidden = true;
      if (res.cookiesUrl) {
        showHubButton("Open Cookies on Hub", res.cookiesUrl);
      }
    } else {
      setMessage((res && res.error) || "Could not reach your hub.", "is-problem");
      els.reportBtn.textContent = "Add site to Hub list";
      els.reportBtn.disabled = false;
    }
  } catch (_) {
    setMessage("Failed to communicate with the Mixtape app.", "is-problem");
    els.reportBtn.textContent = "Add site to Hub list";
    els.reportBtn.disabled = false;
  }
});

els.hubBtn.addEventListener("click", async () => {
  if (!hubActionUrl) return;
  await browser.tabs.create({ url: hubActionUrl });
  window.close();
});

loadState();
