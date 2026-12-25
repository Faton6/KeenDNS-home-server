// Homarr v2.17 Custom Widget CopyButton uses only the secure-context Clipboard API.
// Keep the upstream path on HTTPS, and copy plain text synchronously on the LAN.
const fs = require("node:fs");
const path = require("node:path");

async function copyWidgetText(value) {
  const text = String(value);
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch { /* clipboard permission unavailable */ }
  }
  const old = document.activeElement;
  const field = document.createElement("textarea");
  field.value = text;
  field.readOnly = true;
  field.style.cssText = "position:fixed;top:0;left:0;opacity:0;pointer-events:none";
  document.body.appendChild(field);
  let copied = false;
  try {
    field.focus({preventScroll:true});
    field.select();
    field.setSelectionRange(0, text.length);
    copied = document.execCommand("copy");
  } catch { /* offer manual selection below */ }
  finally {
    field.remove();
    old?.focus?.({preventScroll:true});
  }
  if (!copied) {
    window.prompt("Скопируйте текст вручную (Ctrl+C)", text);
    throw new Error("Clipboard unavailable");
  }
}

function patch(dir) {
  const marker = "/*homeapp-clipboard-v1*/";
  const original = "await navigator.clipboard.writeText(e),a(!0),clearTimeout(l.current)";
  const changes = [];
  for (const name of fs.readdirSync(dir)) {
    if (!name.endsWith(".js")) continue;
    const file = path.join(dir,name);
    const source = fs.readFileSync(file,"utf8");
    if (source.includes(marker)) return;
    const index = source.indexOf(original);
    if (index < 0 || !source.slice(Math.max(0,index-260),index).includes("CopyButton:(")) continue;
    changes.push({file, source, index});
  }
  // Leave newer, unrecognised Homarr builds untouched.
  if (changes.length !== 1) return console.warn("Custom Widget clipboard override skipped");
  const {file,source,index} = changes[0];
  const result = source.slice(0,index) + marker + "await (" + copyWidgetText.toString()
    + ")(e),a(!0),clearTimeout(l.current)" + source.slice(index+original.length);
  new (require("node:vm").Script)(result);
  const tmp = file + ".homeapp";
  fs.writeFileSync(tmp, result, {mode:0o644});
  fs.renameSync(tmp,file);
}

module.exports = {copyWidgetText};
if (require.main === module) patch("/app/apps/nextjs/.next/static/chunks");
