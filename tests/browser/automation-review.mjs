// Seed a disposable authenticated instance through the public application routes.
async function seedReview(password) {
  const parse = text => new DOMParser().parseFromString(text, "text/html");
  async function form(path, fields) {
    const page = parse(await (await fetch(path)).text());
    const csrf = page.querySelector('[name="csrf_token"]').value;
    const response = await fetch(path, {method: "POST", body: new URLSearchParams({csrf_token: csrf, ...fields})});
    if (!response.ok) throw new Error("Fixture form failed at " + path + ": " + response.status);
    return parse(await response.text());
  }
  await form("/login", {username: "operator", password});
  const tokenPage = await form("/account/tokens", {label: "Browser review", scope: "read-write"});
  const token = tokenPage.body.textContent.match(/alm_[A-Za-z0-9_-]{43}/)[0];
  async function post(path, data, credential = token) {
    const response = await fetch(path, {method: "POST", headers: {"Content-Type": "application/json", Authorization: "Bearer "+credential}, body: JSON.stringify(data)});
    if (!response.ok) throw new Error("Fixture API failed at " + path + ": " + response.status);
    return response.json();
  }
  const ids = {};
  for (const [key, name, result, age, enabled] of [
    ["failed","Verify archives","failed",1,true], ["late","Compact logs","success",65,true],
    ["paused","Update index","success",65,true], ["disabled","Old report","failed",1,false],
  ]) {
    const {id} = await post("/api/automations", {name, scheduler_kind:"systemd", schedule:"Daily at 03:00", enabled, expected_interval_minutes:15});
    ids[key] = id;
    await post("/api/automations/"+id+"/runs", {run_id:"browser-fixture",status:result,completed_at:new Date(Date.now()-age*60000).toISOString()});
  }
  const page = "/automations/"+ids.paused+"/control";
  const pair = await form(page,{action:"pair",target:"index",confirm:"pair"});
  const grant = pair.querySelector("#control-credential").textContent.trim();
  const confirmation = parse(await (await fetch(page+"?action=pause")).text());
  const fields = confirmation.querySelector("#control-confirmation form").elements;
  await form(page,{action:"pause",confirm:"pause",pairing_id:fields.pairing_id.value,request_id:fields.request_id.value});
  const poll = "/api/automation-control/poll";
  const {request} = await post(poll,{},grant);
  const now=Math.floor(Date.now()/1000);
  await post(poll,{receipt:{id:request.id,code:"applied"},observed:{enabled:true,paused:true,paused_since:now,running:false,
    effective:"OnCalendar=*-*-* 04:15:00",time_zone:"Europe/Paris",next_at:0,last_at:now-3900,schedule:{kind:"daily",hour:4,minute:15}}},grant);
  return ids;
}

export async function checkAutomations({evaluate,navigate,viewport,password,results}) {
  const check = async (name, expression) => results.push({name, passed: await evaluate(expression)});
  await navigate("/login");
  const ids = await evaluate("(" + seedReview.toString() + ")(" + JSON.stringify(password) + ")");
  const item = "/automations/"+ids.paused;
  await navigate("/automations");
  await check("failed, late and paused jobs lead the list; last run and explicit labels are visible", `(() => {
    const rows=[...document.querySelectorAll("tbody tr")].filter(row=>!row.innerText.includes("Old report"));
    return ["Verify archives","Compact logs","Update index"].every((name,i)=>rows[i].innerText.includes(name))
      && rows[0].querySelector(".badge-warn") && rows[1].querySelector(".badge-pending") && rows[2].querySelector(".badge-paused")
      && [...document.querySelectorAll("th")].some(h=>h.textContent==="Last run") && rows[0].querySelector("time .time-relative")!==null;
  })()`);
  await navigate("/automations?status=late");
  await check("status filter selects late jobs across the inventory", `document.querySelector("select[name=status]").value==="late" &&
    document.querySelectorAll("tbody tr").length===1 && document.querySelector("tbody").innerText.includes("Compact logs")`);
  await navigate(item);
  await check("the operational panel precedes inventory and contains a confirmed pause, drift, results and actions", `(() => {
    const panel=document.querySelector("#overview > section:first-child");
    return panel && ["Last run","Last result","Next run","Paused since","by operator","Success","differs","Run history","Resume","Run now","Change schedule"].every(s=>panel.innerText.includes(s))
      && !document.querySelector(".detail-sidebar").innerText.includes("Run history");
  })()`);
  await check("timestamps have local, relative and exact UTC forms", `(() => {
    const stamp=document.querySelector(".automation-overview time.automation-time");
    const local=new Intl.DateTimeFormat(undefined,{year:"numeric",month:"short",day:"numeric",hour:"numeric",minute:"2-digit",timeZoneName:"short"}).format(new Date(stamp.dateTime));
    return stamp.title.endsWith(" UTC") && stamp.querySelector("[data-local-time]").textContent===local && !!stamp.querySelector(".time-relative").textContent;
  })()`);
  await navigate(item+"/control");
  await check("visible control choices precede request history; raw host details are collapsed", `(() => {
    const actions=document.querySelector(".control-actions"), history=document.querySelector(".control-requests"), technical=document.querySelector(".control-technical");
    return actions.compareDocumentPosition(history)&Node.DOCUMENT_POSITION_FOLLOWING && technical && !technical.open && technical.textContent.includes("OnCalendar")
      && !document.body.innerText.includes("OnCalendar") && !document.querySelector("#control-confirmation") && history.innerText.includes("Result");
  })()`);
  await navigate(item+"/control?action=reschedule");
  await check("all three schedule types share one form with accessible weekly fields", `(() => {
    const form=document.querySelector("#control-confirmation form"), kind=form.elements.kind;
    kind.value="weekly";kind.dispatchEvent(new Event("change",{bubbles:true}));
    return [...kind.options].map(o=>o.value).join(",")==="interval,daily,weekly" &&
      [...form.querySelectorAll("[name=weekdays]")].length===7 && form.elements.hour.offsetWidth>0 && form.elements.minutes.offsetWidth===0;
  })()`);
  await viewport(390);
  await check("mobile request history fits and confirmation copy is beside its checkbox", `(() => {
    const history=document.querySelector(".control-requests"), label=document.querySelector("#control-confirmation [name=confirm]").closest("label");
    const box=label.querySelector("input").getBoundingClientRect(), words=label.querySelector("span").getBoundingClientRect();
    return history.scrollWidth<=history.clientWidth+1 && history.getBoundingClientRect().right<=innerWidth &&
      words.left>=box.right && Math.abs(words.top-box.top)<12;
  })()`);
  await navigate(item+"/control");
  await evaluate('document.querySelector("button[value=sync_documentation]").click()');
  for (let i=0;i<60;i++) {
    if (await evaluate('document.readyState==="complete" && !document.querySelector("button[value=sync_documentation]")')) break;
    await new Promise(resolve=>setTimeout(resolve,50));
  }
  await navigate(item);
  await check("one click updates inventory from the observed schedule and resolves drift", `document.querySelector(".detail-top").textContent.includes("Daily at 04:15") &&
    !document.querySelector(".automation-overview").innerText.includes("differs")`);
  await viewport(1200);
  for (const [path,scope] of [["/","#attention"],["/checks#automation-health","#automation-health"]]) {
    await navigate(path);
    await check("actionable automation categories, counts and record links on "+path, `(() => {
      const groups=[...document.querySelectorAll("${scope} .attn-group")];
      const matches=(title,id)=>{const g=groups.find(el=>el.querySelector(".attn-title")?.textContent.includes(title));
        return g && g.querySelector(".attn-count")?.textContent==="1" && !!g.querySelector('a[href="/automations/'+id+'"]')
          && (${scope==="#attention"} ? !!g.querySelector('.attn-title a[href="/checks#automation-health"]') : true);};
      return matches("Failed automations",${ids.failed}) && matches("Late automations",${ids.late}) &&
        !document.querySelector('${scope} a[href="/automations/${ids.disabled}"], ${scope} a[href="/automations/${ids.paused}"]') &&
        (${scope==="#attention"} ? Number(document.querySelector('a.summary-card[href="/#attention"] b').textContent)===groups.length : true);
    })()`);
  }
}
