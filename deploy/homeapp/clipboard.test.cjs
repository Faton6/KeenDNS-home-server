const test = require("node:test");
const assert = require("node:assert/strict");
const {copyWidgetText} = require("./clipboard.cjs");
const url = "https://orbit.example.org/sub/test";
test("widget copies a text URL in HTTP and HTTPS contexts", async () => {
  let value, field, prompt;
  global.document = {
    createElement(tag) {
      assert.equal(tag, "textarea");
      return {style:{}, focus(){}, select(){}, setSelectionRange(start,end){
        assert.equal(this.value.slice(start,end),url);
      }, remove(){field=null;}};
    },
    body:{appendChild(el){field=el;}},
    execCommand(cmd){ assert.equal(cmd,"copy"); value=field.value; return true; }
  };
  global.window = {prompt(_,text){prompt=text;}};
  for (const clipboard of [undefined, {writeText:async()=>{throw Error();}}, {writeText:async t=>{value=t;}}]) {
    Object.defineProperty(global,"navigator",{configurable:true,value:{clipboard}});
    value=null;
    await copyWidgetText(url);
    assert.equal(value,url);
    assert.equal(field,null);
  }
  navigator.clipboard=undefined;
  document.execCommand=()=>false;
  await assert.rejects(copyWidgetText(url));
  assert.equal(prompt,url);
});
