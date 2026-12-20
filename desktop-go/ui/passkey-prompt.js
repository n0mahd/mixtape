(function () {
  var invoke = window.__TAURI__ && window.__TAURI__.core && window.__TAURI__.core.invoke;
  if (!invoke) return;

  var titleEl = document.getElementById("prompt-title");
  var ledeEl = document.getElementById("prompt-lede");
  var originEl = document.getElementById("prompt-origin");
  var pinLabelEl = document.getElementById("pin-label");
  var pinInput = document.getElementById("pin-input");
  var confirmWrap = document.getElementById("pin-confirm-wrap");
  var confirmInput = document.getElementById("pin-confirm");
  var errorEl = document.getElementById("prompt-error");
  var hintEl = document.getElementById("linux-helper-hint");
  var form = document.getElementById("prompt-form");
  var cancelBtn = document.getElementById("prompt-cancel");
  var submitBtn = document.getElementById("prompt-submit");

  var isCreateFirst = false;

  function showError(msg) {
    errorEl.textContent = msg;
    errorEl.hidden = false;
  }

  function clearError() {
    errorEl.hidden = true;
    errorEl.textContent = "";
  }

  invoke("passkey_prompt_info").then(function (info) {
    originEl.textContent = info.origin + " (" + info.rpId + ")";
    if (info.kind === "create-first-pin") {
      isCreateFirst = true;
      titleEl.textContent = "Create Mixtape passkey";
      ledeEl.textContent = "Choose an unlock PIN or passphrase (at least 6 characters) to encrypt your device passkey.";
      pinLabelEl.textContent = "New unlock PIN or passphrase";
      confirmWrap.hidden = false;
      confirmInput.required = true;
      submitBtn.textContent = "Create passkey";
    } else if (info.kind === "unlock-for-create") {
      titleEl.textContent = "Create Mixtape passkey";
      ledeEl.textContent = "Enter your Mixtape Desktop unlock PIN or passphrase to add a passkey for this hub.";
      submitBtn.textContent = "Create passkey";
    } else {
      titleEl.textContent = "Confirm Mixtape action";
      ledeEl.textContent = "Enter your Mixtape Desktop unlock PIN or passphrase to sign with your passkey.";
      submitBtn.textContent = "Confirm";
    }
    if (info.linuxHelperHint) {
      hintEl.hidden = false;
    }
    pinInput.focus();
  }).catch(function (err) {
    showError(String(err));
  });

  form.addEventListener("submit", function (e) {
    e.preventDefault();
    clearError();
    var pin = pinInput.value;
    if (pin.length < 6) {
      showError("Use at least 6 characters.");
      pinInput.focus();
      return;
    }
    if (isCreateFirst && pin !== confirmInput.value) {
      showError("PIN entries do not match.");
      confirmInput.focus();
      return;
    }
    submitBtn.disabled = true;
    cancelBtn.disabled = true;
    invoke("passkey_prompt_submit", { pin: pin }).then(function () {
      pinInput.value = "";
      confirmInput.value = "";
    }).catch(function (err) {
      submitBtn.disabled = false;
      cancelBtn.disabled = false;
      showError(String(err));
    });
  });

  function cancel() {
    invoke("passkey_prompt_cancel").catch(function () {});
  }

  cancelBtn.addEventListener("click", cancel);
  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") {
      e.preventDefault();
      cancel();
    }
  });
})();
