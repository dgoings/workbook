      // This project's relic schemas: the one section of the settings page's
      // Relics sub-page.
      //
      // It lists each relic type that has a schema, opens one into a plain
      // text editor, and saves the editor's text as the type's next version.
      // A save is `workbook schema put` on the server, so what the page can
      // save and what it refuses are the command's, in the command's words.
      //
      // It takes part in the settings page's one busy rule: every section
      // writes the same configuration, so no save starts while another
      // section's change is in flight, and a save greys their controls while
      // it runs. Its own words go to its own live regions — the section's for
      // the list, and one beside the editor for a save — so a refused save
      // never blanks what another section had to say.
      //
      // A save never throws the person's text away. A refused save keeps the
      // editor as it was and says why beside it, and leaving the editor while
      // it holds text nobody saved asks first, in the page.
      let schemaBusy = false;
      let schemaControls = [];
      // The types and their newest versions, or null while they are read.
      let schemaList = null;
      // The editor that is open, or null when the list is shown: the type,
      // the version it was opened from, the text it started with, and the
      // version of the type that is shown read-only beside it, if any.
      let schemaEditor = null;
      // The question asked before unsaved text is let go, while it is asked:
      // what to do once the person lets it go.
      let schemaLeaving = null;
      let schemaReadGeneration = 0;
      // Which Open the person is waiting for. A newer Open, New schema and
      // leaving the sub-page each move it on, so an answer that arrives after
      // them is dropped instead of replacing what is on screen.
      let schemaOpenGeneration = 0;
      const schemaSendingMessage = "Saving a relic schema.";
      const schemaWritable = Boolean(schemaPanel) && schemaPanel.dataset.schemaWritable === "true";
      const schemaLimit = schemaPanel ? Number(schemaPanel.dataset.schemaLimit) || 0 : 0;
      function schemaReport(kind, message, warnings = []) {
        reportInto(schemaPanelStatus, kind, message, warnings);
      }
      function clearSchemaReport() {
        if (!schemaPanelStatus) return;
        schemaPanelStatus.replaceChildren();
        schemaPanelStatus.dataset.kind = "";
      }
      function schemaEditorReport(kind, message, warnings = []) {
        if (!schemaEditor || !schemaEditor.status) return;
        reportInto(schemaEditor.status, kind, message, warnings);
      }
      function applySchemaBusy() {
        schemaControls.forEach((control) => {
          control.disabled = configBusy() || control.dataset.blocked === "true";
        });
      }
      function schemaPath(relicType, query) {
        return "/api/schemas/" + encodeURIComponent(relicType) + (query ? "?" + query : "");
      }
      // Whether the editor holds text nobody has saved.
      function schemaEditorDirty() {
        if (!schemaEditor || !schemaEditor.textarea || !schemaWritable) return false;
        if (schemaEditor.textarea.value !== schemaEditor.original) return true;
        return Boolean(schemaEditor.typeField && schemaEditor.typeField.value.trim() !== "");
      }
      // A reload or a closed tab would lose the text without a word, and no
      // question of the page's own can be asked there, so the browser asks.
      // The listener stays and answers from the editor as it is at that moment.
      window.addEventListener("beforeunload", (event) => {
        if (!schemaEditorDirty()) return;
        event.preventDefault();
        // What older browsers need before they ask. The words are the browser's.
        event.returnValue = "";
      });
      // Asked by navigate before it leaves for path: true when it has asked
      // the person instead, and will run proceed if they let the text go.
      function holdForUnsavedSchema(path, proceed) {
        if (!schemaEditorDirty()) return false;
        const destination = new URL(path, window.location.href);
        if (destination.pathname + destination.search === window.location.pathname + window.location.search) return false;
        askBeforeLeavingSchema(proceed);
        return true;
      }
      // Back and Forward have already moved the address by the time the page
      // hears of them, so a step away from unsaved text puts the editor's
      // address back and asks; letting the text go takes the step again.
      function holdHistoryStepForUnsavedSchema() {
        if (!schemaEditorDirty() || !schemaEditor.address) return false;
        if (window.location.pathname + window.location.search === schemaEditor.address) return false;
        history.pushState({}, "", schemaEditor.address);
        askBeforeLeavingSchema(() => { history.back(); });
        return true;
      }
      // The question, asked in the page beside the editor: the browser's own
      // confirm() is not something this board can style or test the way it
      // tests its own controls.
      function askBeforeLeavingSchema(proceed) {
        if (!schemaEditor || !schemaEditor.confirm) {
          proceed();
          return;
        }
        schemaLeaving = proceed;
        schemaEditor.confirm.hidden = false;
        const keep = schemaEditor.confirm.querySelector("[data-schema-keep]");
        if (keep) keep.focus();
      }
      function keepEditingSchema() {
        schemaLeaving = null;
        if (!schemaEditor || !schemaEditor.confirm) return;
        schemaEditor.confirm.hidden = true;
        schemaEditor.textarea.focus();
      }
      function discardSchemaEdits() {
        const proceed = schemaLeaving;
        schemaLeaving = null;
        // The text is let go here, before the step it was holding is taken, so
        // that step does not stop to ask again.
        schemaEditor = null;
        renderSchemaPanel();
        if (proceed) proceed();
      }
      async function readSchemas() {
        const generation = ++schemaReadGeneration;
        schemaList = null;
        renderSchemaPanel();
        try {
          const response = await fetch("/api/schemas", { cache: "no-store" });
          const payload = await answerDocument(response);
          if (!response.ok || !payload || payload.format !== "workbook.relic-schemas" ||
              payload.version !== 1 || !Array.isArray(payload.schemas)) {
            throw new Error(payload && payload.error && payload.error.message ||
              "This project's relic schemas could not be read.");
          }
          if (generation !== schemaReadGeneration) return;
          schemaList = payload.schemas;
          renderSchemaPanel();
        } catch (error) {
          if (generation !== schemaReadGeneration) return;
          schemaList = [];
          renderSchemaPanel();
          schemaReport("error", error instanceof Error ? error.message : "This project's relic schemas could not be read.");
        }
      }
      // Reads one version of a type, or its newest when number is zero.
      async function readSchemaVersion(relicType, number) {
        const response = await fetch(schemaPath(relicType, number ? "version=" + number : ""), { cache: "no-store" });
        const payload = await answerDocument(response);
        if (!response.ok || !payload || payload.format !== "workbook.relic-schema" || payload.version !== 1 || !payload.schema) {
          throw new Error(payload && payload.error && payload.error.message ||
            "The schema for " + relicType + " could not be read.");
        }
        return payload.schema;
      }
      async function openSchema(relicType) {
        const generation = ++schemaOpenGeneration;
        schemaReport("", "Reading the schema for " + relicType + ".");
        let view = null;
        try {
          view = await readSchemaVersion(relicType, 0);
        } catch (error) {
          if (generation !== schemaOpenGeneration) return;
          schemaReport("error", error instanceof Error ? error.message : "The schema could not be read.");
          return;
        }
        if (generation !== schemaOpenGeneration) return;
        clearSchemaReport();
        // A type with only its built-in starts from the built-in's text, so a
        // project can save its own by changing what is there.
        schemaEditor = {
          type: relicType, view, original: view.text, expected: view.newest, older: null,
          address: window.location.pathname + window.location.search
        };
        renderSchemaPanel();
        if (schemaEditor && schemaEditor.textarea) schemaEditor.textarea.focus();
      }
      function newSchema() {
        schemaOpenGeneration++;
        clearSchemaReport();
        schemaEditor = {
          type: "", view: null, original: "", expected: "", older: null, creating: true,
          address: window.location.pathname + window.location.search
        };
        renderSchemaPanel();
        if (schemaEditor && schemaEditor.typeField) schemaEditor.typeField.focus();
      }
      // Shows another version of the open type read-only, beside the text
      // being edited, which is kept as it is.
      async function showSchemaVersion(number) {
        if (!schemaEditor || !schemaEditor.view) return;
        const editor = schemaEditor;
        if (!number || number === editor.view.version) {
          editor.older = null;
          renderSchemaPanel();
          return;
        }
        try {
          const older = await readSchemaVersion(editor.type, number);
          if (schemaEditor !== editor) return;
          editor.older = older;
          renderSchemaPanel();
        } catch (error) {
          if (schemaEditor !== editor) return;
          schemaEditorReport("error", error instanceof Error ? error.message : "That version could not be read.");
        }
      }
      function closeSchemaEditor() {
        if (schemaEditorDirty()) {
          askBeforeLeavingSchema(() => {});
          return;
        }
        schemaEditor = null;
        renderSchemaPanel();
      }
      function byteLength(value) {
        return new TextEncoder().encode(value).length;
      }
      function schemaVersionName(view) {
        return view.builtIn ? view.id : view.type + " version " + view.version;
      }
      async function saveSchema() {
        if (configBusy() || !schemaEditor || !schemaWritable) return;
        const editor = schemaEditor;
        const relicType = editor.creating ? editor.typeField.value.trim() : editor.type;
        if (!relicType) {
          schemaEditorReport("error", "Name the relic type this schema is for.");
          return;
        }
        if (editor.creating && (schemaList || []).some((entry) => entry.type === relicType)) {
          schemaEditorReport("error", relicType + " already has a schema. Open it from the list to save a new version of it.");
          return;
        }
        const source = editor.textarea.value;
        if (schemaLimit > 0 && byteLength(source) > schemaLimit) {
          schemaEditorReport("error", "This schema is " + byteLength(source) + " bytes; the limit is " + schemaLimit + " bytes. Nothing was saved.");
          return;
        }
        schemaBusy = true;
        applyConfigBusy();
        schemaEditorReport("", schemaSendingMessage);
        let answer = null;
        try {
          // Quiescence, for the reason every settings change waits: a pending
          // task change was composed against this configuration.
          if (pendingIntents.size > 0) {
            schemaEditorReport("", panelWaitingMessage);
            await settledIntents();
          }
          // Sent once: a save that landed and was sent again would be refused,
          // because the type's newest version would no longer be the one it
          // names.
          const { response } = await sendChange(schemaPath(relicType, "expected=" + encodeURIComponent(editor.expected)), {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: source
          }, false);
          const payload = await answerDocument(response);
          answer = {
            applied: response.ok && Boolean(payload) && payload.format === "workbook.relic-schema-save" && payload.version === 1,
            payload: payload || {},
            response
          };
        } catch (_) {
          answer = null;
        }
        schemaBusy = false;
        applyConfigBusy();
        // The outcome goes beside the editor that sent it while that editor is
        // on screen. Once the person has left it, and perhaps left the
        // sub-page and come back to the sending message, the outcome goes to
        // the panel's own status instead, and the list is read again.
        const onScreen = schemaEditor === editor;
        const report = (kind, message, warnings = []) => {
          if (onScreen) {
            schemaEditorReport(kind, message, warnings);
          } else if (schemaPanel && !schemaPanel.hidden) {
            schemaReport(kind, message, warnings);
          }
        };
        if (!answer) {
          report("error", onScreen
            ? "This schema could not be sent. Nothing was saved, and your text is still here."
            : "The schema for " + relicType + " could not be sent. Nothing was saved.");
          return;
        }
        const payload = answer.payload;
        if (!answer.applied) {
          // The text stays exactly as it was; only the reason is drawn.
          report("error", payload.error && payload.error.message
            ? payload.error.message
            : "This schema was not saved. " + unexplainedRefusal(answer.response, 0));
          return;
        }
        const saved = payload.schema;
        if (onScreen) {
          // The editor now holds what is stored, which is the version a save
          // of the same text would find again.
          editor.type = saved.type;
          editor.view = saved;
          editor.creating = false;
          editor.typeField = null;
          editor.older = null;
          editor.expected = saved.newest;
          editor.original = saved.text;
          editor.textarea.value = saved.text;
          renderSchemaPanel();
        }
        const behind = Number(payload.behind) || 0;
        const lines = [
          behind === 0
            ? "No " + saved.type + " relic is behind it."
            : behind + (behind === 1 ? " " + saved.type + " relic is" : " " + saved.type + " relics are") +
              " behind it; workbook relic migrate moves them to it."
        ].concat((payload.warnings || []).map((warning) => warning.message));
        report("", payload.changed
          ? "Saved " + schemaVersionName(saved) + "."
          : schemaVersionName(saved) + " already holds this schema, so nothing new was saved.", lines);
        readSchemaListQuietly();
      }
      // The list again after a save, so going back to it shows the new
      // version, and a list already on screen is drawn again; it says nothing
      // unless it fails.
      async function readSchemaListQuietly() {
        const generation = schemaReadGeneration;
        try {
          const response = await fetch("/api/schemas", { cache: "no-store" });
          const payload = await answerDocument(response);
          if (generation !== schemaReadGeneration) return;
          if (response.ok && payload && Array.isArray(payload.schemas)) {
            schemaList = payload.schemas;
            if (!schemaEditor && schemaPanel && !schemaPanel.hidden) renderSchemaPanel();
          }
        } catch (_) {
          // The list is read again on the next visit.
        }
      }
      function schemaButton(caption, description, onClick, modifier = "") {
        const control = document.createElement("button");
        control.type = "button";
        control.className = modifier ? "admin-button " + modifier : "admin-button";
        text(control, caption);
        if (description) control.setAttribute("aria-label", withoutDirectionControls(description));
        control.addEventListener("click", onClick);
        schemaControls.push(control);
        control.dataset.blocked = "false";
        control.disabled = configBusy();
        return control;
      }
      function renderSchemaPanel() {
        if (!schemaPanel || !schemaPanelBody) return;
        schemaControls = [];
        if (schemaEditor) {
          schemaPanelBody.replaceChildren(schemaEditorView(schemaEditor));
          return;
        }
        if (schemaList === null) {
          const message = document.createElement("p");
          message.className = "admin-note";
          message.dataset.schemaReading = "";
          text(message, "Reading this project's relic schemas.");
          schemaPanelBody.replaceChildren(message);
          return;
        }
        const list = document.createElement("ul");
        list.className = "admin-statuses";
        list.dataset.schemaList = "";
        for (const entry of schemaList) list.append(schemaRow(entry));
        const parts = [list];
        if (schemaList.length === 0) {
          const none = document.createElement("p");
          none.className = "admin-hint";
          text(none, "No relic type has a schema.");
          parts.push(none);
        }
        if (schemaWritable) {
          const actions = document.createElement("div");
          actions.className = "admin-status__controls admin-schema__actions";
          actions.append(schemaButton("New schema", "Write a schema for a relic type that has none", newSchema));
          parts.push(actions);
        }
        schemaPanelBody.replaceChildren(...parts);
      }
      function schemaRow(entry) {
        const item = document.createElement("li");
        item.className = "admin-status";
        item.draggable = false;
        item.dataset.schemaType = entry.type;
        const name = document.createElement("div");
        name.className = "admin-status__name";
        const token = document.createElement("code");
        token.className = "admin-status__token";
        text(token, entry.type);
        const version = document.createElement("span");
        version.className = "admin-tag";
        version.dataset.schemaVersion = "";
        text(version, entry.builtIn ? "built in: " + entry.id : "version " + entry.version);
        name.append(token, version);
        if (entry.builtIn) {
          const note = document.createElement("span");
          note.className = "admin-schema__note";
          note.dataset.schemaBuiltIn = "";
          text(note, "This project has saved no schema of its own for " + entry.type + ".");
          name.append(note);
        }
        const controls = document.createElement("div");
        controls.className = "admin-status__controls";
        controls.append(schemaButton("Open", "Open the schema for " + entry.type, () => openSchema(entry.type)));
        item.append(name, controls);
        return item;
      }
      function schemaEditorView(editor) {
        const wrapper = document.createElement("div");
        wrapper.className = "admin-schema";
        wrapper.dataset.schemaEditor = editor.creating ? "" : editor.type;
        const heading = document.createElement("div");
        heading.className = "admin-schema__heading";
        const title = document.createElement("h4");
        title.className = "admin-add__title";
        text(title, editor.creating ? "New schema" : "Schema for " + editor.type);
        heading.append(title);
        if (editor.view) {
          const shown = document.createElement("span");
          shown.className = "admin-tag";
          shown.dataset.schemaShown = "";
          text(shown, editor.view.builtIn ? "built in: " + editor.view.id : "version " + editor.view.version);
          heading.append(shown);
        }
        heading.append(schemaButton("Back to the list", "Back to the list of relic schemas", closeSchemaEditor));
        wrapper.append(heading);
        if (editor.view && editor.view.builtIn && schemaWritable) {
          const hint = document.createElement("p");
          hint.className = "admin-hint";
          text(hint, "This is the built-in schema. Saving it, changed or not, makes it this project's own version 1.");
          wrapper.append(hint);
        }
        if (editor.creating) {
          const field = document.createElement("div");
          field.className = "admin-field";
          const label = document.createElement("label");
          label.htmlFor = "schema-type";
          text(label, "Relic type");
          const input = document.createElement("input");
          input.id = "schema-type";
          input.autocomplete = "off";
          input.spellcheck = false;
          input.dataset.schemaTypeField = "";
          input.value = editor.typeField ? editor.typeField.value : "";
          editor.typeField = input;
          field.append(label, input);
          wrapper.append(field);
        }
        // The text being edited. It is kept across renders, so a version shown
        // beside it, a refusal, or a busy change elsewhere never loses it.
        const label = document.createElement("label");
        label.className = "admin-schema__label";
        label.htmlFor = "schema-text";
        text(label, schemaWritable ? "Schema text" : "Schema text (this board cannot save schemas)");
        const textarea = document.createElement("textarea");
        textarea.id = "schema-text";
        textarea.className = "admin-schema__text";
        textarea.spellcheck = false;
        textarea.wrap = "off";
        textarea.rows = 18;
        textarea.dataset.schemaText = "";
        textarea.value = editor.textarea ? editor.textarea.value : editor.original;
        textarea.readOnly = !schemaWritable;
        editor.textarea = textarea;
        wrapper.append(label, textarea);
        // The reason a save was refused, and what a saved one did, beside the
        // text it is about.
        const status = document.createElement("div");
        status.className = "admin__status";
        status.dataset.schemaEditorStatus = "";
        status.setAttribute("role", "status");
        status.setAttribute("aria-live", "polite");
        if (editor.status) {
          status.dataset.kind = editor.status.dataset.kind || "";
          status.replaceChildren(...[...editor.status.childNodes]);
        }
        editor.status = status;
        const controls = document.createElement("div");
        controls.className = "admin-status__controls";
        if (schemaWritable) {
          controls.append(schemaButton("Save", "Save this text as the next version of the schema", saveSchema, "admin-button--primary"));
        }
        if (editor.view && editor.view.versions && editor.view.versions.length > 1) {
          controls.append(schemaVersionPicker(editor));
        }
        wrapper.append(controls, status);
        // The question asked before unsaved text is let go. It ships hidden
        // and is shown in place, beside the text it is about.
        const confirm = document.createElement("div");
        confirm.className = "admin-confirm";
        confirm.dataset.schemaConfirm = "";
        confirm.setAttribute("role", "alertdialog");
        confirm.setAttribute("aria-labelledby", "schema-confirm-text");
        confirm.hidden = schemaLeaving === null;
        const question = document.createElement("p");
        question.id = "schema-confirm-text";
        text(question, "This schema has changes nobody has saved. Leave it and let them go?");
        const choices = document.createElement("div");
        choices.className = "admin-status__controls";
        const discard = document.createElement("button");
        discard.type = "button";
        discard.className = "admin-button admin-button--danger";
        discard.dataset.schemaDiscard = "";
        text(discard, "Discard changes");
        discard.addEventListener("click", discardSchemaEdits);
        const keep = document.createElement("button");
        keep.type = "button";
        keep.className = "admin-button";
        keep.dataset.schemaKeep = "";
        text(keep, "Keep editing");
        keep.addEventListener("click", keepEditingSchema);
        choices.append(discard, keep);
        confirm.append(question, choices);
        editor.confirm = confirm;
        wrapper.append(confirm);
        if (editor.older) {
          const older = document.createElement("div");
          older.className = "admin-field";
          const olderLabel = document.createElement("label");
          olderLabel.htmlFor = "schema-older";
          text(olderLabel, schemaVersionName(editor.older) + ", read-only");
          const olderText = document.createElement("textarea");
          olderText.id = "schema-older";
          olderText.className = "admin-schema__text";
          olderText.readOnly = true;
          olderText.spellcheck = false;
          olderText.wrap = "off";
          olderText.rows = 12;
          olderText.dataset.schemaOlder = String(editor.older.version || 0);
          olderText.value = editor.older.text;
          older.append(olderLabel, olderText);
          wrapper.append(older);
        }
        return wrapper;
      }
      // A chooser of the type's versions: choosing an older one shows it
      // read-only under the editor, and choosing the one being edited puts it
      // away.
      function schemaVersionPicker(editor) {
        const field = document.createElement("div");
        field.className = "admin-field";
        const label = document.createElement("label");
        label.htmlFor = "schema-version";
        text(label, "Show a version");
        const select = document.createElement("select");
        select.id = "schema-version";
        select.dataset.schemaVersionPicker = "";
        for (const entry of editor.view.versions) {
          const option = document.createElement("option");
          option.value = String(entry.version || 0);
          text(option, entry.builtIn ? entry.id : "version " + entry.version + (entry.id === editor.view.newest ? " (newest)" : ""));
          select.append(option);
        }
        select.value = String(editor.older ? editor.older.version || 0 : editor.view.version || 0);
        select.addEventListener("change", () => showSchemaVersion(Number(select.value)));
        field.append(label, select);
        return field;
      }
      function leaveSchemaSection() {
        schemaReadGeneration++;
        schemaOpenGeneration++;
        schemaEditor = null;
        schemaLeaving = null;
        schemaList = null;
        if (!schemaPanel || schemaPanel.hidden) return;
        schemaPanel.hidden = true;
        schemaPanel.remove();
        schemaPanelBody.replaceChildren();
        schemaPanelStatus.replaceChildren();
        schemaPanelStatus.dataset.kind = "";
      }
