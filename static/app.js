(() => {
    "use strict";

    let currentHostname = "";
    let relayData = [];

    const $ = (sel) => document.querySelector(sel);
    const $$ = (sel) => document.querySelectorAll(sel);

    // Fetch current status
    async function loadStatus() {
        try {
            const resp = await fetch("/api/status");
            const data = await resp.json();

            const dot = $("#status-dot");
            const label = $("#status-label");
            const city = $("#status-city");
            const country = $("#status-country");
            const hostname = $("#status-hostname");

            currentHostname = data.hostname || "";

            if (data.connected) {
                dot.classList.add("connected");
                label.textContent = "Connected";
            } else {
                dot.classList.remove("connected");
                label.textContent = "Disconnected";
            }

            city.textContent = data.city || "Unknown";
            country.textContent = data.country || "Unknown";
            hostname.textContent = data.hostname || "unknown";

            // Update active state in relay list if already rendered
            updateActiveCity();
        } catch (e) {
            console.error("Failed to load status:", e);
            $("#status-label").textContent = "Error";
        }
    }

    // Fetch relay list
    async function loadRelays() {
        try {
            const resp = await fetch("/api/relays");
            relayData = await resp.json();
            renderRelays(relayData);
        } catch (e) {
            console.error("Failed to load relays:", e);
            $("#relay-list").innerHTML = '<div class="card">Failed to load relay list</div>';
        }
    }

    function renderRelays(countries) {
        const container = $("#relay-list");
        container.innerHTML = "";

        for (const country of countries) {
            const details = document.createElement("details");
            details.className = "country-section";
            details.dataset.country = country.name.toLowerCase();

            const summary = document.createElement("summary");
            const nameSpan = document.createElement("span");
            nameSpan.innerHTML = `${countryFlag(country.code)} ${country.name}<span class="country-count">${country.cities.length}</span>`;
            summary.appendChild(nameSpan);
            details.appendChild(summary);

            const cityList = document.createElement("div");
            cityList.className = "city-list";

            for (const city of country.cities) {
                const btn = document.createElement("button");
                btn.className = "city-btn";
                btn.dataset.hostname = city.relay.hostname;
                btn.dataset.city = city.name.toLowerCase();
                btn.dataset.cityDisplay = city.name;
                btn.dataset.countryDisplay = country.name;

                const left = document.createElement("span");
                left.textContent = city.name;

                const right = document.createElement("span");
                right.className = "relay-name";
                right.textContent = city.relay.hostname;

                btn.appendChild(left);
                btn.appendChild(right);

                btn.addEventListener("click", () => onCityClick(btn));
                cityList.appendChild(btn);

                // Auto-expand country with active relay
                if (city.relay.hostname === currentHostname) {
                    btn.classList.add("active");
                    details.open = true;
                }
            }

            details.appendChild(cityList);
            container.appendChild(details);
        }
    }

    function updateActiveCity() {
        $$(".city-btn").forEach((btn) => {
            if (btn.dataset.hostname === currentHostname) {
                btn.classList.add("active");
                btn.closest("details").open = true;
            } else {
                btn.classList.remove("active");
            }
        });
    }

    async function onCityClick(btn) {
        const hostname = btn.dataset.hostname;
        const cityName = btn.dataset.cityDisplay;
        const countryName = btn.dataset.countryDisplay;

        if (hostname === currentHostname) return;

        if (!confirm(`Switch to ${cityName}, ${countryName}?`)) return;

        showOverlay(`Switching to ${cityName}...`);

        try {
            const resp = await fetch("/api/switch", {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: JSON.stringify({ hostname }),
            });

            const data = await resp.json();

            if (data.success) {
                showOverlay("Connected! Refreshing...");
                // Wait a moment for services to stabilize, then refresh
                setTimeout(async () => {
                    await loadStatus();
                    hideOverlay();
                }, 2000);
            } else {
                hideOverlay();
                const msg = data.rolled_back
                    ? `Switch failed and was rolled back.\n${data.error}`
                    : `Switch failed: ${data.error}`;
                alert(msg);
            }
        } catch (e) {
            hideOverlay();
            alert("Network error during switch. Check connection.");
        }
    }

    // Search
    function setupSearch() {
        const input = $("#search");
        input.addEventListener("input", () => {
            const query = input.value.toLowerCase().trim();

            $$(".country-section").forEach((section) => {
                const countryMatch = section.dataset.country.includes(query);
                let anyCity = false;

                section.querySelectorAll(".city-btn").forEach((btn) => {
                    const cityMatch = btn.dataset.city.includes(query);
                    const hostnameMatch = btn.dataset.hostname.toLowerCase().includes(query);
                    const visible = countryMatch || cityMatch || hostnameMatch || !query;
                    btn.classList.toggle("hidden", !visible);
                    if (visible) anyCity = true;
                });

                section.classList.toggle("hidden", !anyCity);
                if (query && anyCity) section.open = true;
            });
        });
    }

    // Country code -> flag emoji
    function countryFlag(code) {
        if (!code || code.length !== 2) return "";
        const offset = 0x1f1e6;
        const a = code.toUpperCase().charCodeAt(0) - 65 + offset;
        const b = code.toUpperCase().charCodeAt(1) - 65 + offset;
        return String.fromCodePoint(a, b);
    }

    function showOverlay(text) {
        $("#overlay-text").textContent = text;
        $("#overlay").classList.remove("hidden");
    }

    function hideOverlay() {
        $("#overlay").classList.add("hidden");
    }

    // Init
    async function init() {
        setupSearch();
        await Promise.all([loadStatus(), loadRelays()]);
    }

    if (document.readyState === "loading") {
        document.addEventListener("DOMContentLoaded", init);
    } else {
        init();
    }
})();
