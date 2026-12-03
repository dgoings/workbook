      // ─── A relic's page ───
      //
      // The enforced fields, the properties, the links, a contents list and
      // every part in order with its caption and fields. The relic's own read
      // carries no body text — a relic may hold megabytes of bodies — so each
      // body is read by itself as its part comes within a screen of being
      // seen, at most four at a time, and each once per visit.
      const relicBodyLimit = 4;
      // A part's caption: its heading field, else its title field, else its
      // type.
      function relicPartCaption(part) {
        const fields = part.fields || {};
        for (const name of ["heading", "title"]) {
          if (typeof fields[name] === "string" && fields[name].trim()) return fields[name];
        }
        return part.type || "Part";
      }
      function relicSchemaText(schema) {
        if (!schema) return "open";
        if (schema.version) return (schema.type || "") + " version " + schema.version;
        return (schema.type || "") + " " + (schema.id || "");
      }
      function relicConformanceText(relic) {
        switch (relic.conformance) {
          case "conforms": return "conforms";
          case "not-conforming": return "does not fit its schema: " + (relic.schemaProblem || "");
          case "unknown-schema": return "unknown schema";
          default: return "";
        }
      }
      // The relic's ID with a control that copies it, drawn as the task ID's
      // copy control is. It has a handler of its own rather than the task one,
      // which says "task ID" in what it announces.
      function relicIDCopyControl(relicID) {
        const group = relicElement("span", "task-id-copy-group");
        const control = relicElement("button", "task-id-copy");
        control.type = "button";
        control.setAttribute("aria-label", withoutDirectionControls("Copy full relic ID " + relicID));
        control.append(relicElement("code", "", relicID));
        const status = relicElement("span", "copy-status");
        status.setAttribute("role", "status");
        status.setAttribute("aria-live", "polite");
        control.addEventListener("click", async () => {
          try {
            if (!navigator.clipboard || typeof navigator.clipboard.writeText !== "function") throw new Error("clipboard unavailable");
            await navigator.clipboard.writeText(relicID);
            status.dataset.kind = "success";
            text(status, "Copied");
          } catch (_) {
            status.dataset.kind = "error";
            text(status, "Copy failed");
          }
        });
        group.append(control, status);
        return group;
      }
      function relicSection(className, title, ...nodes) {
        const section = relicElement("section", "relic-section " + className);
        section.append(relicElement("h3", "", title), ...nodes);
        return section;
      }
      // One part, with the place its body is drawn once read. The heading's
      // id is the part's place in the list rather than its ID, so nothing a
      // relic holds becomes an id.
      function relicPartSection(relic, part, index, links, incoming) {
        const section = relicElement("section", "relic-part");
        section.dataset.relicPart = part.id || "";
        const headingID = "relic-part-" + index;
        section.setAttribute("aria-labelledby", headingID);
        const header = relicElement("header", "relic-part__header");
        const heading = relicElement("h3", "", relicPartCaption(part));
        heading.id = headingID;
        const meta = relicElement("p", "relic-part__meta");
        meta.append(relicElement("span", "relic-part__type", part.type || ""), relicElement("code", "relic-part__id", part.id || ""));
        if (part.removed) meta.append(relicBadge("Removed"));
        header.append(heading, meta);
        section.append(header);
        const fields = part.fields || {};
        if (Object.keys(fields).length) section.append(relicValues(fields, "relicField"));
        if (links.length) section.append(relicLinkList(links));
        if (incoming.length) section.append(relicElement("h4", "relic-part__linked-from", "Linked from"), relicIncomingList(incoming));
        if (relicAddressableID(relic.id) && relicAddressableID(part.id)) {
          const past = relicElement("p", "relic-part__history");
          const anchor = relicElement("a", "", "History of this part");
          anchor.href = relicHistoryAddress(relic.id, part.id, false);
          anchor.dataset.relicPartHistory = "";
          anchor.setAttribute("aria-label", withoutDirectionControls("History of the part " + relicPartCaption(part)));
          past.append(anchor);
          section.append(past);
        }
        let body = null;
        if (part.body) {
          body = relicElement("div", "relic-body");
          body.dataset.bodyState = "waiting";
          body.append(relicElement("p", "relic-body__note", "The body is read when this part comes into view."));
          section.append(body);
          if (relicAddressableID(relic.id) && relicAddressableID(part.id)) {
            const footer = relicElement("p", "relic-body__open");
            const open = relicElement("a", "", "Open in new tab");
            open.href = relicBodyPath(relic.id, part.id);
            open.target = "_blank";
            open.rel = "noopener noreferrer";
            open.dataset.relicBodyOpen = "";
            open.setAttribute("aria-label", withoutDirectionControls("Open the body of " + relicPartCaption(part) + " in a new tab"));
            footer.append(open);
            section.append(footer);
          }
        }
        return { section, body };
      }
      // Draws a body once its read is back, and only then says what it is.
      function drawRelicBody(container, read) {
        const settle = (state, ...nodes) => {
          container.replaceChildren(...nodes);
          container.dataset.bodyState = state;
        };
        if (read.failure) {
          settle("error", relicElement("p", "relic-body__error", read.message));
          return;
        }
        const body = read.document.part && read.document.part.body;
        if (!body) {
          settle("error", relicElement("p", "relic-body__error", "This part has no body."));
          return;
        }
        if (typeof body.base64 === "string") {
          settle("binary", relicElement("p", "relic-body__note", "not text, " + attachmentSize(body.bytes)));
          return;
        }
        if (typeof body.text !== "string") {
          settle("error", relicElement("p", "relic-body__error", "This body could not be read."));
          return;
        }
        const format = String(body.format || "").trim().toLowerCase();
        if (format === "md" || format === "markdown") {
          const rendered = relicElement("div", "markdown relic-body__markdown");
          renderMarkdown(rendered, body.text, { tables: true });
          settle("drawn", rendered);
          return;
        }
        if (format === "html" || format === "htm") {
          const label = relicElement("p", "relic-body__label", "HTML, shown as source");
          label.dataset.bodyLabel = "";
          settle("drawn", label, relicElement("pre", "relic-body__source", body.text));
          return;
        }
        settle("drawn", relicElement("pre", "relic-body__source", body.text));
      }
      // Reads the bodies of one relic page as their parts near the screen.
      //
      // The parts are watched rather than their bodies, because a part off the
      // screen skips drawing its contents (content-visibility) and a watcher
      // inside it would be asked about a box that is not drawn. A part counts
      // as near within one screen above or below what is seen. A near part
      // waits in a queue; one that leaves before its read starts leaves the
      // queue, and a read once started is the part's only read this visit.
      // data-bodies-pending on the view counts the reads waiting or running.
      function relicBodyLoader(relicID, draw, drawn) {
        const watched = new Map();
        const queue = [];
        let running = 0;
        let stopped = false;
        // The near zone is measured against whichever scrolls. That changes
        // when a window narrows or a phone turns, so the watcher is made again
        // then: one still measuring against a main that no longer scrolls would
        // find every part near, or none.
        let scroller = relicScroller();
        let observer = null;
        const report = () => { relicView.dataset.bodiesPending = String(queue.length + running); };
        const start = async (entry) => {
          entry.started = true;
          observer.unobserve(entry.section);
          running += 1;
          entry.body.dataset.bodyState = "loading";
          const read = await readRelicJSON("/api/relics/" + encodeURIComponent(relicID) + "/parts/" + encodeURIComponent(entry.partID),
            "This body could not be read from this checkout.");
          running -= 1;
          if (stopped || draw !== relicDraws) return;
          drawRelicBody(entry.body, read);
          // The room a quiet redraw held for the part is given back.
          entry.section.style.removeProperty("min-height");
          drawn();
          pump();
        };
        const pump = () => {
          while (!stopped && running < relicBodyLimit && queue.length) start(queue.shift());
          if (!stopped) report();
        };
        const noticed = (records) => {
          records.forEach((record) => {
            const entry = watched.get(record.target);
            if (!entry || entry.started) return;
            const queued = queue.indexOf(entry);
            if (record.isIntersecting && queued < 0) queue.push(entry);
            if (!record.isIntersecting && queued >= 0) queue.splice(queued, 1);
          });
          pump();
        };
        // Watches every part not yet read against what scrolls now. The queue
        // is emptied first: the new watcher reports each part afresh, and a
        // part the old one found near may not be.
        const watchParts = () => {
          if (observer) observer.disconnect();
          queue.length = 0;
          observer = new IntersectionObserver(noticed, { root: scroller, rootMargin: "100% 0px 100% 0px" });
          watched.forEach((entry) => { if (!entry.started) observer.observe(entry.section); });
          report();
        };
        const resized = () => {
          const now = relicScroller();
          if (stopped || now === scroller) return;
          scroller = now;
          watchParts();
        };
        window.addEventListener("resize", resized);
        watchParts();
        return {
          watch(section, body, partID) {
            watched.set(section, { section, body, partID, started: false });
            observer.observe(section);
          },
          stop() {
            stopped = true;
            window.removeEventListener("resize", resized);
            observer.disconnect();
            queue.length = 0;
          },
        };
      }
      // The parts an address could name: the one with that full ID, or every one
      // whose ID starts with it.
      function relicPartMatches(parts, wanted) {
        if (!wanted) return [];
        const upper = wanted.toUpperCase();
        const exact = parts.find((part) => String(part.id || "").toUpperCase() === upper);
        if (exact) return [exact];
        return parts.filter((part) => String(part.id || "").toUpperCase().startsWith(upper));
      }
      // The part an address names, by its full ID or a prefix only it has.
      function relicAddressedPart(parts, wanted) {
        const matches = relicPartMatches(parts, wanted);
        return matches.length === 1 ? matches[0] : null;
      }
      // What scrolls a relic page: main on a wide screen, and the document,
      // answered as null, on a phone.
      function relicScroller() { return getComputedStyle(main).overflowY === "visible" ? null : main; }
      // The part kept in its place while the bodies above it draw and push it
      // down, until the reader scrolls for themselves: the one an address
      // brought into view, or the one a quiet redraw found them reading, with
      // offset, its distance below the top of what scrolls. Scroll anchoring
      // would be the browser's way to do this, and it does not hold across parts
      // that skip drawing their contents.
      let relicPinned = null;
      for (const gesture of ["wheel", "touchmove", "keydown", "pointerdown"]) {
        window.addEventListener(gesture, () => { relicPinned = null; }, { passive: true, capture: true });
      }
      function relicKeepPinnedPart() {
        if (!relicPinned || !relicPinned.section.isConnected) return;
        if (relicPinned.offset === null) {
          relicPinned.section.scrollIntoView({ block: "start" });
          return;
        }
        const scroller = relicScroller();
        const top = scroller ? scroller.getBoundingClientRect().top : 0;
        (scroller || document.scrollingElement).scrollTop += relicPinned.section.getBoundingClientRect().top - top - relicPinned.offset;
      }
      // Marks the part an address names and answers its section.
      function relicMarkPart(partID) {
        relicView.querySelectorAll("[data-relic-part][aria-current]").forEach((section) => section.removeAttribute("aria-current"));
        if (!partID) return null;
        const section = [...relicView.querySelectorAll("[data-relic-part]")].find((candidate) => candidate.dataset.relicPart === partID);
        if (!section) return null;
        section.setAttribute("aria-current", "true");
        return section;
      }
      // Marks the addressed part and brings it into view.
      function relicFocusPart(partID) {
        const section = relicMarkPart(partID);
        relicPinned = section ? { section, offset: null } : null;
        relicKeepPinnedPart();
      }
      // Where the reader is on the page about to be drawn again: how far it is
      // scrolled, the parts in sight with where each stands, and the height of
      // every part.
      function relicReadingPlace() {
        const scroller = relicScroller();
        const frame = scroller ? scroller.getBoundingClientRect() : null;
        const top = frame ? frame.top : 0;
        // What is in sight ends where the scrolling pane ends, not the window.
        const bottom = frame ? frame.bottom : window.innerHeight;
        const scrolled = (scroller || document.scrollingElement).scrollTop;
        const place = { scrolled, inSight: [], heights: new Map() };
        relicView.querySelectorAll("[data-relic-part]").forEach((section) => {
          const box = section.getBoundingClientRect();
          place.heights.set(section.dataset.relicPart, box.height);
          // A reader at the very top stays there, whatever is drawn above the parts.
          if (scrolled > 0 && box.bottom > top && box.top < bottom) {
            place.inSight.push({ id: section.dataset.relicPart, offset: box.top - top });
          }
        });
        return place;
      }
      // Puts the reader back after a redraw. A part waiting for its body is held
      // at the height it had, so nothing moves while the bodies are read again.
      // The first part that was in sight and is still on the page goes back to
      // where it stood; with none, the page goes back as far as it was scrolled.
      function relicReturnTo(place) {
        const sections = new Map();
        relicView.querySelectorAll("[data-relic-part]").forEach((section) => {
          const id = section.dataset.relicPart;
          sections.set(id, section);
          if (place.heights.has(id) && section.querySelector("[data-body-state]")) {
            section.style.minHeight = place.heights.get(id) + "px";
          }
        });
        const kept = place.inSight.find((part) => sections.has(part.id));
        relicPinned = kept ? { section: sections.get(kept.id), offset: kept.offset } : null;
        if (kept) relicKeepPinnedPart();
        else (relicScroller() || document.scrollingElement).scrollTop = place.scrolled;
      }
      // ─── A task's relics ───
      //
      // The section of a task's page listing the links relics have to the task.
      // It is one served element, mounted under the comment thread, and a board
      // that cannot read a task's relics serves none, which is the whole of the
      // gate. It is read once when the page opens for a task, and never on the
      // board's poll or after a change to the task: relics move only with a
      // relic command, so the poll would read the same links again. With no
      // links it stays hidden. data-task-relics-state says when what is drawn
      // is complete. The read's warnings are not drawn in it: they go to a
      // notice of their own with the board's other notices, shown while the
      // task's page is open, so they are seen even when no link can be read.
      const taskRelicsSection = document.querySelector("[data-task-relics]");
      const taskRelicsNotice = document.querySelector("[data-task-relics-notice]");
      function hideTaskRelicWarnings() {
        if (!taskRelicsNotice) return;
        taskRelicsNotice.hidden = true;
        taskRelicsNotice.replaceChildren();
      }
      function showTaskRelicWarnings(messages) {
        if (!taskRelicsNotice) return;
        if (messages.length === 0) {
          hideTaskRelicWarnings();
          return;
        }
        const report = relicElement("div", "notice__report");
        report.dataset.kind = "warning";
        const lines = relicElement("div", "notice__lines");
        messages.forEach((message) => {
          const note = relicElement("p", "", message);
          note.dataset.taskRelicsWarning = "";
          lines.append(note);
        });
        const dismiss = relicElement("button", "", "Dismiss");
        dismiss.type = "button";
        dismiss.addEventListener("click", hideTaskRelicWarnings);
        report.append(lines, dismiss);
        taskRelicsNotice.replaceChildren(report);
        taskRelicsNotice.hidden = false;
      }
      // The read the section was last drawn for. It is replaced by the next
      // task's, so an answer that lands late draws nothing.
      let taskRelicsRead = null;
      function mountTaskRelics(taskID, thread) {
        if (!taskRelicsSection) return;
        thread.after(taskRelicsSection);
        // The same page drawn again keeps what it has.
        if (taskRelicsRead && taskRelicsRead.taskID === taskID) return;
        taskRelicsRead = { taskID };
        hideTaskRelicWarnings();
        taskRelicsSection.hidden = true;
        taskRelicsSection.replaceChildren();
        taskRelicsSection.dataset.taskRelicsState = relicLoading;
        readTaskRelics(taskRelicsRead);
      }
      function leaveTaskRelics() {
        taskRelicsRead = null;
        hideTaskRelicWarnings();
      }
      async function readTaskRelics(wanted) {
        const read = await readRelicJSON("/api/tasks/" + encodeURIComponent(wanted.taskID) + "/relics",
          "This task's relics could not be read from this checkout.");
        if (taskRelicsRead !== wanted) return;
        const heading = relicElement("h3", "", "Relics");
        heading.id = "task-relics-title";
        const settle = (state, shown, ...nodes) => {
          taskRelicsSection.replaceChildren(heading, ...nodes);
          taskRelicsSection.hidden = !shown;
          taskRelicsSection.dataset.taskRelicsState = state;
        };
        if (read.failure) {
          settle(relicError, true, relicNotice(read.message));
          return;
        }
        const links = Array.isArray(read.document.relics) ? read.document.relics : [];
        showTaskRelicWarnings((Array.isArray(read.document.warnings) ? read.document.warnings : [])
          .filter((warning) => warning && warning.message)
          .map((warning) => String(warning.message)));
        const list = relicElement("ul", "task-relics__list");
        links.forEach((link) => list.append(taskRelicRow(link)));
        settle(relicReady, links.length > 0, list);
      }
      // One link to the task: the relic's title, linking to the relic or to the
      // part the link is from, then the relationship, the relic's type, the
      // part's type and the relic's marks.
      function taskRelicRow(link) {
        const row = relicElement("li", "task-relics__row");
        row.dataset.taskRelic = "";
        const addressable = relicAddressableID(link.relic) && (!link.part || relicAddressableID(link.part));
        const title = relicElement(addressable ? "a" : "span", "task-relics__title", link.title || link.relic || "Untitled relic");
        if (addressable) title.href = link.part ? relicPartPath(link.relic, link.part) : relicPath(link.relic);
        row.append(title, relicElement("span", "relic-link__rel", link.rel || ""), relicElement("span", "task-relics__type", link.type || ""));
        if (link.part) row.append(relicElement("span", "task-relics__part", "part: " + (link.partType || link.part)));
        if (link.retired) row.append(relicBadge("Retired"));
        if (link.deleted) row.append(relicBadge("Deleted"));
        if (link.removedAt) row.append(relicBadge("Removed on " + recordedAt(link.removedAt)));
        return row;
      }

      // What a relic's page was drawn from, as far as it can change: the
      // relic's head, and what other tasks and relics decide — the states of
      // its links' targets, the links into it and the warnings.
      function relicPageSignature(viewDocument) {
        const relic = viewDocument.relic || {};
        return JSON.stringify([relic.head, relic.links, relic.linkedFrom, viewDocument.warnings]);
      }
      // place, when given, is where a reader of the page being replaced was.
      function drawRelicPage(current, viewDocument, draw, place) {
        const relic = viewDocument.relic || {};
        const parts = Array.isArray(relic.parts) ? relic.parts : [];
        const links = Array.isArray(relic.links) ? relic.links : [];
        const title = relic.title || relic.id || "Untitled relic";
        document.title = withoutDirectionControls(title + boardTitleSuffix);
        const readonly = relicElement("p", "relic-view__note", "Relics are changed with ");
        readonly.dataset.relicReadonly = "";
        readonly.append(relicElement("code", "", "workbook relic update"), document.createTextNode("."));
        const lines = [readonly];
        if (relicAddressableID(relic.id)) {
          const past = relicElement("p", "relic-view__note");
          const anchor = relicElement("a", "", "History");
          anchor.href = relicHistoryAddress(relic.id, "", false);
          anchor.dataset.relicHistory = "";
          past.append(anchor);
          lines.push(past);
        }
        if (relic.retired || relic.deleted) {
          const badges = relicElement("p", "relic-badges");
          if (relic.retired) badges.append(relicBadge("Retired"));
          if (relic.deleted) badges.append(relicBadge("Deleted"));
          lines.push(badges);
        }
        const nodes = [relicViewHeader(title, ...lines)];
        const addressed = relicAddressedPart(parts, current.part);
        if (current.part && !addressed) {
          const shared = relicPartMatches(parts, current.part).length;
          nodes.push(relicNotice(shared > 1
            ? "Part prefix " + current.part + " matches " + shared + " parts; use more characters."
            : "No part " + current.part + " in this relic."));
        }
        (Array.isArray(viewDocument.warnings) ? viewDocument.warnings : []).forEach((warning) => {
          if (warning && warning.message) nodes.push(relicElement("p", "relic-warning", warning.message));
        });
        const facts = relicElement("dl", "relic-facts");
        relicFact(facts, "type", "Type", relic.type || "");
        relicFact(facts, "id", "ID", relicIDCopyControl(relic.id || ""));
        relicFact(facts, "author", "Author", relic.author || "");
        relicFact(facts, "created", "Created", relicTime(relic.createdAt));
        relicFact(facts, "updated", "Updated", relicTime(relic.updatedAt));
        relicFact(facts, "schema", "Schema", relicSchemaText(relic.schema));
        const conformance = relicConformanceText(relic);
        if (conformance) relicFact(facts, "conformance", "Conformance", conformance);
        nodes.push(facts);
        const properties = relic.properties || {};
        if (Object.keys(properties).length) nodes.push(relicSection("relic-properties", "Properties", relicValues(properties, "relicProperty")));
        // A link from a part is drawn under that part; every other one is the
        // relic's own.
        const partIDs = new Set(parts.map((part) => part.id));
        const ownLinks = links.filter((link) => !link.from || !partIDs.has(link.from));
        if (ownLinks.length) nodes.push(relicSection("relic-own-links", "Links", relicLinkList(ownLinks)));
        // A link into a part is drawn under that part; one into the whole
        // relic is listed here.
        const incoming = Array.isArray(relic.linkedFrom) ? relic.linkedFrom : [];
        const ownIncoming = incoming.filter((entry) => !entry.toPart || !partIDs.has(entry.toPart));
        if (ownIncoming.length) nodes.push(relicSection("relic-linked-from", "Linked from", relicIncomingList(ownIncoming)));
        if (parts.length) {
          const contents = relicElement("nav", "relic-contents");
          contents.setAttribute("aria-label", "Parts");
          const list = relicElement("ol", "");
          parts.forEach((part) => {
            const item = relicElement("li", "");
            const caption = relicPartCaption(part);
            if (relicAddressableID(relic.id) && relicAddressableID(part.id)) {
              const anchor = relicElement("a", "", caption);
              anchor.href = relicPartPath(relic.id, part.id) + (current.removed ? "?removed=1" : "");
              item.append(anchor);
            } else {
              text(item, caption);
            }
            list.append(item);
          });
          contents.append(relicElement("h3", "", "Parts"), list);
          nodes.push(contents);
        }
        delete relicView.dataset.bodiesPending;
        const loader = relicBodyLoader(relic.id || current.id, draw, relicKeepPinnedPart);
        relicBodies = loader;
        const sections = parts.map((part, index) => {
          const drawn = relicPartSection(relic, part, index, links.filter((link) => link.from && link.from === part.id),
            incoming.filter((entry) => entry.toPart && entry.toPart === part.id));
          if (drawn.body) loader.watch(drawn.section, drawn.body, part.id || "");
          return drawn.section;
        });
        nodes.push(...sections);
        relicView.replaceChildren(...nodes);
        if (place) {
          relicMarkPart(addressed ? addressed.id : "");
          relicReturnTo(place);
        } else {
          relicFocusPart(addressed ? addressed.id : "");
        }
        relicView.dataset.relicState = relicReady;
      }
      async function readRelicPage(current, draw, quiet) {
        const query = current.removed ? "?removed=include" : "";
        const read = await readRelicJSON("/api/relics/" + encodeURIComponent(current.id) + query,
          "This relic could not be read from this checkout.");
        if (draw !== relicDraws) return;
        if (read.failure) {
          if (!quiet) relicFailure(read, read.failure === "not-found" ? "No relic " + current.id + " in this checkout." : read.message);
          return;
        }
        const relic = read.document.relic || {};
        const signature = relicPageSignature(read.document);
        if (quiet && relicShown && relicShown.signature === signature) return;
        // A prefix is accepted wherever an ID is, and the address is put back
        // with the full IDs once they are known, so an address copied from here
        // always names them.
        const addressed = relicAddressedPart(Array.isArray(relic.parts) ? relic.parts : [], current.part);
        if (relicAddressableID(relic.id) && (!current.part || addressed)) {
          const full = (addressed ? relicPartPath(relic.id, addressed.id) : relicPath(relic.id)) + window.location.search;
          if (full !== window.location.pathname + window.location.search) history.replaceState({}, "", full);
          relicDrawnAddress = relicPanelAddress();
        }
        relicOpened(relic.id || current.id);
        // A quiet read replaces the page a reader is on, so their place is
        // taken first.
        const place = quiet ? relicReadingPlace() : null;
        if (quiet) stopRelicBodies();
        relicShown = { address: relicDrawnAddress, signature, current, relicID: relic.id };
        drawRelicPage(current, read.document, draw, place);
      }
