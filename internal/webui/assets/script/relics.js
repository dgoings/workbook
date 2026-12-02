      // ─── Relics ─────────────────────────────────────────────────────────────
      //
      // The relic pages: the list and a relic with its parts. Every string a
      // relic carries — its title, its type, its fields and properties, its
      // bodies, its author, the rel of its links — was written by a teammate,
      // so nothing here ever reads one as markup. Every node is built with
      // createElement and filled with text(), which drops direction controls,
      // or drawn by renderMarkdown, which builds nodes and nothing else. A
      // relic string reaches an attribute only as an href built from an ID
      // that has been checked to be one, or as a data-, aria- or title value.
      //
      // The view is read when its route is drawn and again when the tab comes
      // back into sight, and never on the board's poll: the board does not
      // fetch relics, so a poll would only ever read this checkout's own refs
      // again. The view reports what it has finished drawing in
      // data-relic-state — loading, ready, error or not-found — and each body in
      // data-body-state, set only once the DOM for that state is complete, so a
      // reader of the page (a test, an assistive tool) waits on a state rather
      // than on time.
      const relicView = document.querySelector("[data-relic-view]");
      // The two panes around it: the shell holds the sidebar and the view, which
      // is the main panel, and the back link a one-pane layout offers.
      const relicShell = document.querySelector("[data-relic-shell]");
      const relicSidebar = document.querySelector("[data-relic-sidebar]");
      const relicBackLink = document.querySelector("[data-relic-list-link]");
      // The view's states, written once as a list. One of them is spelled like
      // a status this board ships with, and the script names no status as a
      // literal of its own (see TestClientScriptNamesNoStatusOfItsOwn), so the
      // four are read out of one string rather than written four times.
      const [relicLoading, relicReady, relicError, relicNotFound] = "loading ready error not-found".split(" ");
      const relicsHeaderLink = document.querySelector("a.header-link[href=\"/relics\"]");
      // The address the view was last drawn for, and a count of the draws, so a
      // read that lands after the reader has moved on draws nothing.
      let relicDrawnAddress = null;
      let relicDraws = 0;
      // What the view is showing, for the read a returning tab makes: the
      // address it answers and a signature of the document it was drawn from.
      let relicShown = null;
      // The open relic page's body loader, stopped when the page goes.
      let relicBodies = null;

      // The views that are relic routes. The history and diff views are drawn
      // in their own place in renderRoute.
      function relicRouteView(view) {
        return view === "relics" || view === "relic" || view === "relic-history" || view === "relic-diff";
      }
      // An ID this page will build an address from: letters, digits and dashes,
      // which is every task, relic and part ID Workbook writes. Anything else is
      // drawn as text and linked nowhere.
      function relicAddressableID(id) {
        return typeof id === "string" && /^[A-Za-z0-9-]{1,200}$/.test(id);
      }
      function relicPath(relicID) { return "/relics/" + encodeURIComponent(relicID); }
      function relicPartPath(relicID, partID) { return relicPath(relicID) + "/parts/" + encodeURIComponent(partID); }
      function relicBodyPath(relicID, partID) { return relicPartPath(relicID, partID) + "/body"; }
      // The filters every relic address carries: the list's type, whether it
      // shows retired and deleted relics, and the text searched for in titles.
      // They are query parameters of every address under /relics, whatever the
      // page, so Back, Forward, a reload and a copied link bring the same view.
      const relicFilterNames = ["type", "retired", "deleted", "q"];
      function relicFiltersFromURL(url) {
        const params = url.searchParams;
        return { type: params.get("type") || "", retired: params.get("retired") === "1", deleted: params.get("deleted") === "1", q: params.get("q") || "" };
      }
      // The filters as a query, written in one fixed order so one state has one
      // address.
      function relicFilterQuery(filters) {
        const params = new URLSearchParams();
        if (filters.type) params.set("type", filters.type);
        if (filters.retired) params.set("retired", "1");
        if (filters.deleted) params.set("deleted", "1");
        if (filters.q) params.set("q", filters.q);
        return params.toString();
      }
      // An address with the filters written after whatever it already asks for.
      function relicWithFilters(address, filters) {
        const query = relicFilterQuery(filters);
        return query ? address + (address.includes("?") ? "&" : "?") + query : address;
      }
      function relicsAddress(filters) { return relicWithFilters("/relics", filters); }
      // The address as the main panel sees it: what names the relic, the part
      // and the history or diff asked for, without the filters, which belong to
      // the sidebar. A change of filters is a change of address and no change of
      // what the panel shows.
      function relicPanelAddress(href = window.location.href) {
        const url = new URL(href, window.location.href);
        relicFilterNames.forEach((name) => url.searchParams.delete(name));
        return url.pathname + url.search;
      }
      // The filters now in force. The address holds them across a reload; this
      // holds them between one search keystroke and the next.
      let relicFilters = relicFiltersFromURL(new URL(window.location.href));
      // Goes to a relic address, with the filters in force.
      function relicNavigate(address) { navigate(relicWithFilters(address, relicFilters)); }
      // The route an address under /relics names.
      function relicRoute(url) {
        const params = url.searchParams;
        const filters = relicFiltersFromURL(url);
        if (url.pathname === "/relics") return { view: "relics", filters };
        const segments = url.pathname.split("/").slice(2);
        let names;
        try { names = segments.map((segment) => decodeURIComponent(segment)); } catch (_) { return { view: "unknown" }; }
        if (names.some((name) => name === "")) return { view: "unknown" };
        const removed = params.get("removed") === "1";
        if (names.length === 1) return { view: "relic", id: names[0], part: "", removed, filters };
        if (names.length === 3 && names[1] === "parts") return { view: "relic", id: names[0], part: names[2], removed, filters };
        if (names.length === 2 && names[1] === "history") return { view: "relic-history", id: names[0], filters };
        if (names.length === 2 && names[1] === "diff") return { view: "relic-diff", id: names[0], filters };
        return { view: "unknown" };
      }

      // One read of a relic route's JSON. It answers the document, or what went
      // wrong: "not-found" for a 404 and "error" for anything else, with the
      // server's own message, which already names the relic and says to run
      // `workbook validate` for a damaged one.
      async function readRelicJSON(path, fallback) {
        let response;
        try { response = await fetch(path, { cache: "no-store" }); }
        catch (_) { return { failure: "error", message: fallback }; }
        let payload = null;
        try { payload = await response.json(); } catch (_) { payload = null; }
        if (response.ok && payload) return { document: payload };
        const message = payload && payload.error && typeof payload.error.message === "string" ? payload.error.message : fallback;
        return { failure: response.status === 404 ? "not-found" : "error", message };
      }

      // Small builders. Each fills its node with text() and nothing else.
      function relicElement(tagName, className, value) {
        const element = document.createElement(tagName);
        if (className) element.className = className;
        if (value !== undefined && value !== null) text(element, String(value));
        return element;
      }
      function relicBadge(label) {
        const badge = relicElement("span", "relic-badge", label);
        badge.dataset.relicBadge = "";
        return badge;
      }
      function relicNotice(message) {
        const notice = relicElement("p", "relic-notice", message);
        notice.dataset.relicNotice = "";
        notice.setAttribute("role", "alert");
        return notice;
      }
      // A time as this board draws a change's: the reader's own clock and
      // format, with the stored instant in the datetime attribute.
      function relicTime(value) {
        const when = relicElement("time", "", value ? recordedAt(value) : "");
        if (value) when.dateTime = String(value);
        return when;
      }
      // One row of a description list, its value marked with data-relic-fact
      // so a reader of the page can find it by name.
      function relicFact(list, name, label, value) {
        const term = relicElement("dt", "", label);
        const description = document.createElement("dd");
        description.dataset.relicFact = name;
        if (value instanceof Node) description.append(value);
        else text(description, value == null ? "" : String(value));
        list.append(term, description);
      }
      // A property's or a field's value, by its JSON type: a string as its text,
      // a number, a boolean or null as JSON, and an array or an object as
      // indented JSON in a block of its own. All of it is text.
      function relicValue(value) {
        if (typeof value === "string") return relicElement("span", "relic-value", value);
        if (value === null || typeof value !== "object") return relicElement("code", "relic-value", JSON.stringify(value));
        return relicElement("pre", "relic-value relic-value--json", JSON.stringify(value, null, 2));
      }
      // A <dl> of a relic's properties or a part's fields, in name order, each
      // value marked with marker so it can be found by name.
      function relicValues(values, marker) {
        const list = relicElement("dl", "relic-values");
        Object.keys(values || {}).sort().forEach((name) => {
          const description = document.createElement("dd");
          description.dataset[marker] = name;
          description.append(relicValue(values[name]));
          list.append(relicElement("dt", "", name), description);
        });
        return list;
      }

      // The words a link is marked with for each state its target can be in. A
      // missing target is one this checkout does not hold, so it gets no link.
      const relicTargetMarks = new Map([
        ["removed", "removed"], ["deleted", "deleted"], ["missing", "not in this checkout"], ["retired", "retired"],
      ]);
      // A link's pointer, a JSON object locating something inside its target,
      // which Workbook does not interpret: its members as labelled values.
      function relicPointer(pointer) {
        if (!pointer || typeof pointer !== "object" || Object.keys(pointer).length === 0) return null;
        const box = relicElement("div", "relic-link__pointer");
        box.append(relicElement("span", "relic-link__pointer-label", "Pointer"), relicValues(pointer, "relicPointer"));
        return box;
      }
      // A target's address as an anchor when href names one, else as text.
      function relicLinkTarget(label, href) {
        const target = relicElement(href ? "a" : "span", "relic-link__target", label);
        if (href) target.href = href;
        return target;
      }
      // One link a relic or a part has, drawn as `<rel> → <target>`, with the
      // mark of its target's state, then note, when given, and its pointer.
      //
      // This is the one place a link out is drawn, for a relic's page and for a
      // diff alike. A task target links to the task's page, with its title when
      // this board holds the task; a relic or a part target links to its page,
      // a removed part's with the removed parts shown, since the page without
      // them does not hold it.
      function relicLinkItem(link, note) {
        const item = relicElement("li", "relic-link");
        item.dataset.relicLink = "";
        item.append(relicElement("span", "relic-link__rel", link.rel || ""), document.createTextNode(" → "));
        const to = link.to || {};
        const state = link.targetState || (link.targetRemoved ? "removed" : "");
        const held = state !== "missing";
        if (to.task) {
          const task = relicAddressableID(to.task) ? latestTasks.find((candidate) => candidate.id === to.task) : null;
          const label = to.task + (task && task.title ? " " + task.title : "");
          item.append(relicLinkTarget(label, held && relicAddressableID(to.task) ? taskPath(to.task) : ""));
        } else {
          const address = to.part ? (to.relic || "") + "#" + to.part : (to.relic || "");
          let href = "";
          if (held && relicAddressableID(to.relic)) {
            if (!to.part) href = relicPath(to.relic);
            else if (relicAddressableID(to.part)) {
              href = relicPartPath(to.relic, to.part) + (state === "removed" ? "?removed=1" : "");
            }
          }
          item.append(relicLinkTarget(address, href));
        }
        if (relicTargetMarks.has(state)) item.append(document.createTextNode(" (" + relicTargetMarks.get(state) + ")"));
        if (note) item.append(document.createTextNode(" " + note));
        const pointer = relicPointer(link.pointer);
        if (pointer) item.append(pointer);
        return item;
      }
      function relicLinkList(links) {
        const list = relicElement("ul", "relic-links");
        links.forEach((link) => list.append(relicLinkItem(link)));
        return list;
      }
      // One link another relic, or a part of one, has to what is shown, drawn
      // as `<relic title> · <from part type> <rel>`, linking to where it is
      // from, with its pointer.
      function relicIncomingItem(entry) {
        const item = relicElement("li", "relic-link");
        item.dataset.relicLinkedFrom = "";
        const label = (entry.title || entry.relic || "Untitled relic") + (entry.fromType ? " · " + entry.fromType : "");
        let href = "";
        if (relicAddressableID(entry.relic)) {
          if (!entry.from) href = relicPath(entry.relic);
          else if (relicAddressableID(entry.from)) href = relicPartPath(entry.relic, entry.from);
        }
        item.append(relicLinkTarget(label, href), document.createTextNode(" "),
          relicElement("span", "relic-link__rel", entry.rel || ""));
        const pointer = relicPointer(entry.pointer);
        if (pointer) item.append(pointer);
        return item;
      }
      function relicIncomingList(entries) {
        const list = relicElement("ul", "relic-links");
        entries.forEach((entry) => list.append(relicIncomingItem(entry)));
        return list;
      }

      // The view's header: its one h2, and what is said under it.
      function relicViewHeader(title, ...lines) {
        const header = relicElement("header", "relic-view__header");
        const heading = relicElement("h2", "", title);
        heading.id = "relic-view-title";
        header.append(heading, ...lines);
        return header;
      }
      // Puts the view into a state with what it draws for that state, in that
      // order: the DOM first and the state after, so a reader waiting on the
      // state finds everything the state promises.
      function relicSettle(state, ...nodes) {
        relicView.replaceChildren(...nodes);
        relicView.dataset.relicState = state;
      }
      function relicFailure(read, notFoundText) {
        if (read.failure === "not-found") {
          document.title = "Relic not found" + boardTitleSuffix;
          relicSettle(relicNotFound, relicViewHeader("Relic not found"), relicNotice(notFoundText));
          return;
        }
        document.title = "Relics unavailable" + boardTitleSuffix;
        relicSettle(relicError, relicViewHeader("Relics unavailable"), relicNotice(read.message));
      }


      // ─── The sidebar ───
      //
      // The list of relics, beside whichever one is open. It is read once for
      // each choice of showing retired and deleted relics, drawn once, and kept
      // while the main panel changes: opening a relic marks its row and leaves
      // the rest alone, and the type and the search text narrow what is
      // shown out of what has been read, with no request of their own.
      let relicSide = null;
      let relicSideParts = null;
      // Counts the reads, so one that lands after a newer one began draws nothing.
      let relicSideReads = 0;
      // The relic the main panel is on, as the address names it (an ID or a
      // prefix of one, until the page's read says which), and the link that
      // marks it in the sidebar.
      let relicOpenID = "";
      let relicMarked = null;
      // Where the sidebar was scrolled when it was last in sight, which a
      // one-pane layout loses with the pane and a visit to another page loses
      // with the shell.
      let relicSideScrolled = 0;
      let relicSideCentered = false;
      // The draw the main panel is waiting on the list for, at /relics.
      let relicListWaiting = null;

      function relicSideBuild() {
        if (relicSideParts) return relicSideParts;
        const form = relicElement("form", "relic-filters");
        form.setAttribute("role", "search");
        form.setAttribute("aria-label", "Find relics");
        form.addEventListener("submit", (event) => event.preventDefault());

        const searchField = relicElement("div", "relic-search");
        const searchLabel = relicElement("label", "", "Search titles");
        searchLabel.htmlFor = "relic-search-input";
        searchField.append(searchLabel);
        const search = document.createElement("input");
        search.id = "relic-search-input";
        search.type = "search";
        search.className = "relic-search__input";
        search.autocomplete = "off";
        search.spellcheck = false;
        search.dataset.relicSearch = "";
        const clear = relicElement("button", "relic-search__clear", "Clear");
        clear.type = "button";
        clear.hidden = true;
        clear.dataset.relicSearchClear = "";
        clear.setAttribute("aria-label", "Clear the search");
        const searchRow = relicElement("div", "relic-search__row");
        searchRow.append(search, clear);
        searchField.append(searchRow);

        const typeField = relicElement("label", "relic-filters__field");
        typeField.append(relicElement("span", "", "Type"));
        const select = document.createElement("select");
        select.dataset.relicFilter = "type";
        typeField.append(select);
        const toggle = (name, label) => {
          const wrapper = relicElement("label", "relic-filters__toggle");
          const box = document.createElement("input");
          box.type = "checkbox";
          box.dataset.relicFilter = name;
          wrapper.append(box, relicElement("span", "", label));
          return { wrapper, box };
        };
        const retired = toggle("retired", "Show retired");
        const deleted = toggle("deleted", "Show deleted");
        form.append(searchField, typeField, retired.wrapper, deleted.wrapper);

        const count = relicElement("p", "relic-sidebar__count");
        count.dataset.relicCount = "";
        count.setAttribute("role", "status");
        count.setAttribute("aria-live", "polite");
        const notice = relicElement("p", "relic-notice");
        notice.dataset.relicSidebarNotice = "";
        notice.setAttribute("role", "alert");
        notice.hidden = true;
        const head = relicElement("div", "relic-sidebar__head");
        head.append(relicElement("h2", "relic-sidebar__title", "Relics"), form, count, notice);

        const empty = relicElement("p", "relic-view__empty", "No relics match.");
        empty.dataset.relicEmpty = "";
        empty.hidden = true;
        const list = relicElement("ul", "relic-list");
        list.setAttribute("aria-label", "Relic list");
        const scroll = relicElement("div", "relic-sidebar__scroll");
        scroll.dataset.relicSidebarScroll = "";
        scroll.append(empty, list);
        scroll.addEventListener("scroll", () => { if (scroll.clientHeight) relicSideScrolled = scroll.scrollTop; }, { passive: true });

        const note = relicElement("p", "relic-view__note", "Relics this checkout holds; run ");
        note.dataset.relicNote = "";
        note.append(relicElement("code", "", "workbook sync"), document.createTextNode(" to fetch teammates' changes."));
        relicSidebar.replaceChildren(head, scroll, note);

        relicSideParts = { search, clear, select, retired: retired.box, deleted: deleted.box, count, notice, empty, list, scroll };
        // Typing narrows the list as it goes and rewrites the address in
        // place: a keystroke is not a place to go Back to.
        search.addEventListener("input", () => relicSearched(search.value));
        clear.addEventListener("click", () => { search.value = ""; relicSearched(""); search.focus(); });
        // A choice of type or of what to show is a place to go Back to.
        const chosen = () => ({ type: select.value, retired: retired.box.checked, deleted: deleted.box.checked, q: relicFilters.q });
        form.addEventListener("change", (event) => { if (event.target !== search) navigate(relicWithFilters(relicPanelAddress(), chosen())); });
        return relicSideParts;
      }
      function relicSearched(value) {
        relicFilters = { ...relicFilters, q: value };
        history.replaceState({}, "", relicWithFilters(relicPanelAddress(), relicFilters));
        relicSideParts.clear.hidden = !value;
        if (relicBackLink) relicBackLink.href = relicsAddress(relicFilters);
        applyRelicSidebar();
      }

      function relicUpdated(summary) {
        const time = Date.parse(summary.updatedAt || summary.createdAt || "");
        return Number.isNaN(time) ? 0 : time;
      }
      // One relic's row: its title linking to it, its badges, its type and the
      // date it was last changed.
      function relicSideEntry(summary) {
        const row = relicElement("li", "relic-row");
        row.dataset.relicRow = summary.id || "";
        const title = summary.title || summary.id || "Untitled relic";
        const addressable = relicAddressableID(summary.id);
        const heading = relicElement(addressable ? "a" : "span", "relic-row__title", title);
        if (addressable) heading.href = relicPath(summary.id);
        const line = relicElement("div", "relic-row__line");
        line.append(heading);
        if (summary.retired || summary.deleted) {
          const badges = relicElement("span", "relic-badges");
          if (summary.retired) badges.append(relicBadge("Retired"));
          if (summary.deleted) badges.append(relicBadge("Deleted"));
          line.append(badges);
        }
        const meta = relicElement("p", "relic-row__meta");
        meta.append(relicElement("span", "relic-row__type", summary.type || ""), relicTime(summary.updatedAt || summary.createdAt));
        row.append(line, meta);
        return { id: summary.id || "", type: summary.type || "", folded: withoutDirectionControls(title).toLowerCase(),
          row, link: addressable ? heading : null, href: "" };
      }
      // Newest change first, the ID ordering relics changed at the same moment.
      function relicSideEntries(summaries) {
        return summaries.map((summary) => ({ summary, time: relicUpdated(summary) }))
          .sort((a, b) => b.time - a.time || (a.summary.id < b.summary.id ? -1 : a.summary.id > b.summary.id ? 1 : 0))
          .map((item) => relicSideEntry(item.summary));
      }
      function relicSideAPIPath(side) {
        const params = new URLSearchParams();
        if (side.retired) params.set("retired", "include");
        if (side.deleted) params.set("deleted", "include");
        const query = params.toString();
        return "/api/relics" + (query ? "?" + query : "");
      }
      // The entry for the open relic: the one with that ID, or the only one
      // whose ID starts with it.
      function relicSideOpenEntry() {
        if (!relicOpenID || !relicSide) return null;
        const wanted = relicOpenID.toUpperCase();
        const exact = relicSide.entries.find((entry) => entry.id.toUpperCase() === wanted);
        if (exact) return exact;
        const near = relicSide.entries.filter((entry) => entry.id.toUpperCase().startsWith(wanted));
        return near.length === 1 ? near[0] : null;
      }
      function relicMarkSidebar() {
        if (relicMarked) relicMarked.removeAttribute("aria-current");
        relicMarked = null;
        const entry = relicSideOpenEntry();
        if (!entry || !entry.link || !entry.row.isConnected) return;
        entry.link.setAttribute("aria-current", "true");
        relicMarked = entry.link;
      }
      // Brings the marked row into the sidebar's view: centered on a first
      // load, and otherwise only as far as it takes to be seen, so a click on
      // a row already in view moves nothing.
      function relicRevealOpen(center) {
        const scroll = relicSideParts && relicSideParts.scroll;
        if (!relicMarked || !scroll || !scroll.clientHeight) return;
        const box = scroll.getBoundingClientRect();
        const row = relicMarked.closest("li").getBoundingClientRect();
        if (center) scroll.scrollTop += row.top - box.top - (box.height - row.height) / 2;
        else if (row.top < box.top) scroll.scrollTop -= box.top - row.top;
        else if (row.bottom > box.bottom) scroll.scrollTop += row.bottom - box.bottom;
      }
      // Sets the controls to the filters in force, with the type menu offering
      // every type the list holds, and the one in force even when it holds none.
      function relicSyncControls() {
        const parts = relicSideParts;
        const types = relicSide.types.includes(relicFilters.type) || !relicFilters.type ? relicSide.types : relicSide.types.concat([relicFilters.type]);
        const offered = [""].concat(types);
        if (offered.join("\n") !== [...parts.select.options].map((option) => option.value).join("\n")) {
          parts.select.replaceChildren(...offered.map((type) => {
            const option = relicElement("option", "", type || "All types");
            option.value = type;
            return option;
          }));
        }
        parts.select.value = relicFilters.type;
        parts.retired.checked = relicFilters.retired;
        parts.deleted.checked = relicFilters.deleted;
        if (parts.search.value !== relicFilters.q) parts.search.value = relicFilters.q;
        parts.clear.hidden = !relicFilters.q;
      }
      // Draws what the filters keep of what was read. The rows are made once
      // and moved in and out of the list, so narrowing is a pass over the list
      // and a change of its children, never a read or a redraw of every row.
      function applyRelicSidebar() {
        const parts = relicSideBuild();
        const side = relicSide;
        relicSyncControls();
        relicSidebar.dataset.relicSidebarState = side.state;
        parts.notice.hidden = side.state !== relicError;
        if (side.state === relicError) text(parts.notice, side.message);
        const query = relicFilters.q.toLowerCase();
        const shown = side.entries.filter((entry) => (!relicFilters.type || entry.type === relicFilters.type) &&
          (!query || entry.folded.includes(query)));
        // A list that is the one already drawn is left alone, so a click on a
        // row, which only moves the mark, cannot move what is scrolled.
        const drawn = side.shown;
        if (!drawn || drawn.length !== shown.length || shown.some((entry, index) => entry !== drawn[index])) {
          parts.list.replaceChildren(...shown.map((entry) => entry.row));
          side.shown = shown;
        }
        shown.forEach((entry) => {
          if (!entry.link) return;
          const href = relicWithFilters(relicPath(entry.id), relicFilters);
          if (href !== entry.href) { entry.href = href; entry.link.setAttribute("href", href); }
        });
        const total = side.entries.length;
        let counted = "";
        if (side.state === relicReady) {
          const noun = shown.length === 1 && total === 1 ? " relic" : " relics";
          counted = shown.length === total ? shown.length + noun : shown.length + " of " + total + " relics";
        }
        text(parts.count, counted);
        parts.empty.hidden = side.state !== relicReady || shown.length > 0;
        relicMarkSidebar();
      }
      async function readRelicSidebar(side, quiet) {
        const read = ++relicSideReads;
        const answer = await readRelicJSON(relicSideAPIPath(side), "The relics could not be read from this checkout.");
        if (read !== relicSideReads || relicSide !== side) return;
        if (answer.failure) {
          // A read made quietly keeps what is on screen.
          if (quiet) return;
          side.state = relicError;
          side.message = answer.message;
          applyRelicSidebar();
          settleRelicsMain();
          return;
        }
        const document_ = answer.document;
        const signature = JSON.stringify(document_);
        if (quiet && side.state === relicReady && side.signature === signature) return;
        const scroll = relicSideParts.scroll;
        const place = scroll.scrollTop;
        side.signature = signature;
        side.shown = null;
        side.entries = relicSideEntries(Array.isArray(document_.relics) ? document_.relics : []);
        side.types = Array.isArray(document_.types) ? document_.types.filter((type) => typeof type === "string") : [];
        side.state = relicReady;
        side.message = "";
        applyRelicSidebar();
        if (quiet || relicSideCentered) {
          scroll.scrollTop = place;
          relicRevealOpen(false);
        } else {
          relicSideCentered = true;
          relicRevealOpen(true);
        }
        settleRelicsMain();
      }
      // Draws the sidebar for the filters of the route being drawn. fresh is
      // whether the main panel is being drawn too, which is when a list that
      // failed is asked for again.
      function syncRelicSidebar(current, fresh) {
        relicSideBuild();
        relicFilters = { ...current.filters };
        relicOpenID = current.view === "relics" ? "" : current.id;
        if (relicBackLink) relicBackLink.href = relicsAddress(relicFilters);
        if (!relicSide || relicSide.retired !== relicFilters.retired || relicSide.deleted !== relicFilters.deleted ||
            (fresh && relicSide.state === relicError)) {
          relicSide = { retired: relicFilters.retired, deleted: relicFilters.deleted, state: relicLoading, entries: [], shown: null, types: [], signature: "", message: "" };
          applyRelicSidebar();
          readRelicSidebar(relicSide, false);
          return;
        }
        applyRelicSidebar();
        relicRevealOpen(false);
      }
      // The main panel at /relics, once the list it sits beside is known.
      function settleRelicsMain() {
        if (relicListWaiting === null || relicListWaiting !== relicDraws || relicSide.state === relicLoading) return;
        relicListWaiting = null;
        if (relicSide.state === relicError) {
          relicFailure({ failure: "error", message: relicSide.message }, relicSide.message);
          return;
        }
        document.title = "Relics" + boardTitleSuffix;
        const choose = relicElement("p", "relic-view__note", "Choose a relic from the list.");
        choose.dataset.relicChoose = "";
        relicSettle(relicReady, relicViewHeader("Relics", choose));
      }
      // Names the relic the main panel has read, in full, so its row is marked
      // whether the address gave its whole ID or a prefix.
      function relicOpened(relicID) {
        relicOpenID = relicID;
        if (relicSide) { relicMarkSidebar(); relicRevealOpen(false); }
      }

      // ─── The route ───
      // Puts the shell into main, with the pane that shows. The sidebar's
      // scroll is put back after it has been out of the page or out of sight,
      // which a scrolled box does not survive.
      function mountRelicShell(current) {
        const scroll = relicSideBuild().scroll;
        const open = current.view === "relics" ? "false" : "true";
        const remount = main.firstElementChild !== relicShell;
        const flipped = relicShell.dataset.relicOpen !== open;
        // Read now, not from the scroll event, which has not run if the reader
        // scrolled in this very frame.
        if (scroll.clientHeight) relicSideScrolled = scroll.scrollTop;
        relicShell.hidden = false;
        relicView.hidden = false;
        relicShell.dataset.relicOpen = open;
        if (remount) main.replaceChildren(relicShell);
        if ((remount || flipped) && scroll.clientHeight) scroll.scrollTop = relicSideScrolled;
      }
      // Draws a relic route, or keeps what is drawn when the route is the one
      // already on screen: renderRoute runs again for the same address when the
      // board's first task read lands, and a reader halfway down a relic must
      // not be sent back to its top. A change of filters alone is such a route:
      // it moves the sidebar and leaves the panel.
      function renderRelicRoute(current) {
        if (relicsHeaderLink) relicsHeaderLink.setAttribute("aria-current", "page");
        const address = relicPanelAddress();
        const unchanged = main.firstElementChild === relicShell && address === relicDrawnAddress;
        mountRelicShell(current);
        syncRelicSidebar(current, !unchanged);
        if (unchanged) return;
        // Another part of the relic already drawn: the page is marked and
        // scrolled rather than read again.
        if (current.view === "relic" && relicShown && relicShown.current.view === "relic" &&
            relicShown.relicID === current.id && relicShown.current.removed === current.removed &&
            relicView.dataset.relicState === relicReady) {
          const drawn = [...relicView.querySelectorAll("[data-relic-part]")].map((section) => ({ id: section.dataset.relicPart }));
          const addressed = relicAddressedPart(drawn, current.part);
          if (!current.part || addressed) {
            relicDrawnAddress = address;
            relicShown.current = current;
            relicFocusPart(addressed ? addressed.id : "");
            if (!addressed) { main.scrollTop = 0; window.scrollTo(0, 0); }
            return;
          }
        }
        stopRelicBodies();
        relicDraws += 1;
        relicDrawnAddress = address;
        relicShown = null;
        document.title = (current.view === "relics" ? "Relics" : "Loading relic") + boardTitleSuffix;
        relicSettle(relicLoading, relicViewHeader(current.view === "relics" ? "Relics" : "Loading relic"),
          relicElement("p", "relic-view__note", "Reading relics from this checkout."));
        if (current.view === "relics") {
          relicListWaiting = relicDraws;
          settleRelicsMain();
        } else {
          readRelicPage(current, relicDraws, false);
        }
      }
      // Leaving the relic routes: the loader stops, so no body read is started
      // for a page nobody is on, and the header link stops saying it is current.
      function leaveRelicRoute() {
        if (!relicView) return;
        if (relicSideParts && relicSideParts.scroll.clientHeight) relicSideScrolled = relicSideParts.scroll.scrollTop;
        stopRelicBodies();
        relicDraws += 1;
        relicDrawnAddress = null;
        relicShown = null;
        relicListWaiting = null;
        relicShell.hidden = true;
        relicView.hidden = true;
        if (relicsHeaderLink) relicsHeaderLink.removeAttribute("aria-current");
      }
      function stopRelicBodies() {
        if (relicBodies) relicBodies.stop();
        relicBodies = null;
      }
      // A link inside the panes goes to its relic with the filters in force,
      // so a relic opened from another relic or from a part's history leaves
      // the sidebar as it was. Links to anything else are the page's own.
      if (relicView) {
        relicShell.addEventListener("click", (event) => {
          if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
          const anchor = event.target && event.target.closest && event.target.closest("a[href]");
          if (!anchor || (anchor.target && anchor.target !== "_self") || anchor.hasAttribute("download")) return;
          const url = new URL(anchor.href, window.location.href);
          if (url.origin !== window.location.origin || !(url.pathname === "/relics" || url.pathname.startsWith("/relics/"))) return;
          if (relicFilterNames.some((name) => url.searchParams.has(name))) return;
          event.preventDefault();
          navigate(relicWithFilters(url.pathname + url.search + url.hash, relicFilters));
        });
        // A tab that comes back into sight reads its relics again and redraws
        // only what changed, since a teammate's changes may have been fetched
        // meanwhile.
        document.addEventListener("visibilitychange", () => {
          if (document.visibilityState !== "visible" || main.firstElementChild !== relicShell || !relicSide) return;
          readRelicSidebar(relicSide, true);
          if (relicShown && relicShown.current.view === "relic") readRelicPage(relicShown.current, relicDraws, true);
        });
      }
