(() => {
  "use strict";

  const $ = (selector) => document.querySelector(selector);
  const favoriteStorageKey = "mullgate-favorites";
  let currentHostname = "";
  let relayData = [];
  let onlyFavorites = false;
  let switching = false;
  let expandedCountries = new Set();
  let favorites = new Set();

  try {
    favorites = new Set(JSON.parse(localStorage.getItem(favoriteStorageKey) || "[]"));
  } catch {
    favorites = new Set();
  }

  function formatBytes(value) {
    if (!Number.isFinite(Number(value))) return "—";
    let bytes = Number(value);
    let unit = 0;
    const units = ["B", "KB", "MB", "GB", "TB"];
    while (bytes >= 1000 && unit < units.length - 1) {
      bytes /= 1000;
      unit++;
    }
    return `${bytes.toFixed(unit ? 1 : 0)} ${units[unit]}`;
  }

  async function requestJSON(url, options) {
    const response = await fetch(url, options);
    let data;
    try {
      data = await response.json();
    } catch {
      throw new Error(`Request failed (${response.status})`);
    }
    if (!response.ok) throw new Error(data.error || `Request failed (${response.status})`);
    return data;
  }

  async function loadStatus() {
    try {
      const data = await requestJSON("/api/status");
      currentHostname = data.hostname || "";
      $("#status-dot").classList.toggle("connected", !!data.connected);
      $("#connection-title").textContent = data.connected ? "Connected" : "Disconnected";
      $("#status-city").textContent = data.city || (data.connected ? "Route active" : "No active route");
      $("#status-country").textContent = data.country || "";
      $("#public-ip").textContent = data.public_ip || "IP unavailable";
      $("#status-hostname").textContent = data.hostname || "—";
      $("#rx-total").textContent = formatBytes(data.rx_bytes);
      $("#tx-total").textContent = formatBytes(data.tx_bytes);
      updateActiveServer();
      return true;
    } catch (error) {
      currentHostname = "";
      $("#status-dot").classList.remove("connected");
      $("#connection-title").textContent = "Status unavailable";
      $("#status-city").textContent = "—";
      $("#status-country").textContent = "";
      $("#public-ip").textContent = "IP unavailable";
      $("#status-hostname").textContent = "—";
      $("#rx-total").textContent = "—";
      $("#tx-total").textContent = "—";
      updateActiveServer();
      announce(`Could not load connection status: ${error.message}`);
      return false;
    }
  }

  async function loadRelays() {
    try {
      relayData = await requestJSON("/api/relays");
      renderRelays();
    } catch (error) {
      $("#relay-list").replaceChildren();
      $("#empty-state").hidden = false;
      $("#empty-state").textContent = `Could not load locations: ${error.message}`;
    }
  }

  function relayEntries() {
    const entries = [];
    relayData.forEach((country) => {
      (country.cities || []).forEach((city) => {
        const relays = city.relays || (city.relay ? [city.relay] : []);
        relays.forEach((relay) => entries.push({ country, city, relay }));
      });
    });
    return entries;
  }

  function renderRelays() {
    const root = $("#relay-list");
    const query = $("#search").value.trim().toLowerCase();
    const groups = new Map();
    root.replaceChildren();

    relayEntries().forEach(({ country, city, relay }) => {
      const hostname = relay.hostname || "";
      if (onlyFavorites && !favorites.has(hostname)) return;
      if (query && ![country.name, city.name, hostname].some((value) => (value || "").toLowerCase().includes(query))) return;
      if (!groups.has(country.name)) groups.set(country.name, { country, cities: new Map() });
      const cities = groups.get(country.name).cities;
      if (!cities.has(city.name)) cities.set(city.name, []);
      cities.get(city.name).push(relay);
    });

    let count = 0;
    groups.forEach(({ country, cities }) => {
      const section = document.createElement("details");
      section.className = "country-section";
      section.dataset.country = country.name;
      const cityRelays = [...cities.values()];
      section.open = !!query || expandedCountries.has(country.name) ||
        cityRelays.some((relays) => relays.some((relay) => relay.hostname === currentHostname));

      const summary = document.createElement("summary");
      const title = document.createElement("span");
      title.textContent = `${countryFlag(country.code)}  ${country.name}`;
      const total = cityRelays.reduce((sum, relays) => sum + relays.length, 0);
      const totalLabel = document.createElement("span");
      totalLabel.className = "country-count";
      totalLabel.textContent = `${total}`;
      summary.append(title, totalLabel);
      section.append(summary);

      cities.forEach((relays, cityName) => {
        const cityHeading = document.createElement("div");
        cityHeading.className = "city-heading";
        cityHeading.textContent = cityName;
        section.append(cityHeading);

        relays.forEach((relay) => {
          const hostname = relay.hostname || "";
          const row = document.createElement("div");
          row.className = "server-row";
          const server = document.createElement("button");
          server.type = "button";
          server.className = "server";
          server.dataset.hostname = hostname;
          const info = document.createElement("span");
          info.className = "server-info";
          const name = document.createElement("strong");
          name.textContent = hostname || "Unknown server";
          const label = document.createElement("small");
          label.textContent = hostname === currentHostname ? "CURRENT" : "";
          info.append(name, label);
          server.append(info);
          server.addEventListener("click", () => switchTo(hostname, cityName, country.name));

          const favorite = document.createElement("button");
          favorite.type = "button";
          favorite.className = "favorite";
          favorite.setAttribute("aria-label", favorites.has(hostname)
            ? `Remove ${hostname} from favorites`
            : `Add ${hostname} to favorites`);
          favorite.setAttribute("aria-pressed", favorites.has(hostname));
          favorite.textContent = favorites.has(hostname) ? "★" : "☆";
          favorite.addEventListener("click", (event) => {
            event.stopPropagation();
            expandedCountries = new Set(
              [...document.querySelectorAll(".country-section[open]")].map((item) => item.dataset.country),
            );
            if (favorites.has(hostname)) favorites.delete(hostname);
            else favorites.add(hostname);
            localStorage.setItem(favoriteStorageKey, JSON.stringify([...favorites]));
            renderRelays();
          });

          row.append(server, favorite);
          section.append(row);
          count++;
        });
      });
      root.append(section);
    });

    $("#route-count").textContent = `${count} ${count === 1 ? "server" : "servers"}`;
    $("#favorite-count").textContent = favorites.size;
    $("#empty-state").hidden = count !== 0;
    updateActiveServer();
  }

  function updateActiveServer() {
    document.querySelectorAll(".server").forEach((server) => {
      const active = server.dataset.hostname === currentHostname;
      server.classList.toggle("active", active);
      server.querySelector("small").textContent = active ? "CURRENT" : "";
    });
  }

  function confirmSwitch(city, country) {
    const dialog = $("#confirm");
    if (dialog.open) return Promise.resolve(false);
    $("#confirm-title").textContent = `Switch to ${city}, ${country}?`;
    dialog.returnValue = "";
    return new Promise((resolve) => {
      dialog.addEventListener("close", () => resolve(dialog.returnValue === "switch"), { once: true });
      dialog.showModal();
    });
  }

  async function switchTo(hostname, city, country) {
    if (!hostname || switching || hostname === currentHostname) return;
    if (!await confirmSwitch(city, country) || switching) return;

    switching = true;
    $("#overlay").classList.remove("hidden");
    $("#overlay-text").textContent = `Switching to ${city}…`;
    try {
      const result = await requestJSON("/api/switch", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Mullgate": "1" },
        body: JSON.stringify({ hostname }),
      });
      if (!result.success) {
        throw new Error(`${result.rolled_back ? "Switch failed; previous route restored. " : ""}${result.error || "Could not switch route."}`);
      }

      $("#overlay-text").textContent = "Confirming connection…";
      let confirmed = false;
      for (let attempt = 0; attempt < 4; attempt++) {
        await new Promise((resolve) => setTimeout(resolve, 900));
        if (await loadStatus() && currentHostname === hostname) {
          confirmed = true;
          break;
        }
      }
      if (confirmed) {
        announce(`Connected through ${city}, ${country}.`);
      } else {
        announce(`Switch requested, but ${city} is not yet confirmed. Check the current connection status.`);
      }
    } catch (error) {
      announce(error.message || "Switch failed. Please try again.");
    } finally {
      switching = false;
      $("#overlay").classList.add("hidden");
    }
  }

  function announce(message) {
    const notice = $("#notice");
    notice.textContent = message;
    notice.classList.add("show");
    clearTimeout(announce.timer);
    announce.timer = setTimeout(() => notice.classList.remove("show"), 5000);
  }

  function countryFlag(code) {
    if (!/^[a-z]{2}$/i.test(code || "")) return "◎";
    return String.fromCodePoint(...code.toUpperCase().split("").map((letter) => 127397 + letter.charCodeAt(0)));
  }

  $("#search").addEventListener("input", renderRelays);
  $("#favorite-filter").addEventListener("click", () => {
    onlyFavorites = true;
    $("#favorite-filter").classList.add("active");
    $("#favorite-filter").setAttribute("aria-pressed", "true");
    $("#all-filter").classList.remove("active");
    $("#all-filter").setAttribute("aria-pressed", "false");
    renderRelays();
  });
  $("#all-filter").addEventListener("click", () => {
    onlyFavorites = false;
    $("#favorite-filter").classList.remove("active");
    $("#favorite-filter").setAttribute("aria-pressed", "false");
    $("#all-filter").classList.add("active");
    $("#all-filter").setAttribute("aria-pressed", "true");
    renderRelays();
  });
  $("#relay-list").addEventListener("toggle", (event) => {
    if (!event.target.matches(".country-section")) return;
    if (event.target.open) expandedCountries.add(event.target.dataset.country);
    else expandedCountries.delete(event.target.dataset.country);
  }, true);
  $("#confirm-cancel").addEventListener("click", () => $("#confirm").close("cancel"));
  $("#confirm-switch").addEventListener("click", () => $("#confirm").close("switch"));
  $("#confirm").addEventListener("click", (event) => {
    if (event.target !== event.currentTarget) return;
    const box = event.currentTarget.getBoundingClientRect();
    const inside = event.clientX >= box.left && event.clientX <= box.right &&
      event.clientY >= box.top && event.clientY <= box.bottom;
    if (!inside) event.currentTarget.close("cancel");
  });
  document.addEventListener("keydown", (event) => {
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
      event.preventDefault();
      $("#search").focus();
    }
  });

  Promise.all([loadStatus(), loadRelays()]);
  setInterval(loadStatus, 30000);
})();
