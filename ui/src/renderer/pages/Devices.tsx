import type { JSX } from "preact";
import { useState } from "preact/hooks";
import type { PageContext } from "../app";
import { Badge, Confirm, Dialog, Empty, NotSupported, PageHead } from "../components";
import { getApi, getWebSession } from "../api";
import { useT } from "../i18n";
import { useCopy } from "../design-copy";
import { useResource } from "../hooks";
import { Icon } from "../icons";
import { ago, formatTime } from "../lib/format";
import { PAIR_TAG_CHOICES } from "../lib/pair";
import { deviceInfoState, lacksDeviceTag, relayStats, sortPeers } from "../lib/devices";
import type { Peer } from "../../shared/control";
import { PairDocuments } from "./pairing/PairDocuments";
import { PairDiscovery } from "./pairing/PairDiscovery";
import { PairManual } from "./pairing/PairConnectForm";
import { PairPassword } from "./pairing/PairPassword";
import { Offers } from "./pairing/Offers";
import { Share } from "./pairing/Share";
import { CloudflareTunnel } from "./pairing/CloudflareTunnel";
import { PathPriority } from "./pairing/PathPriority";
import { DirectPath } from "./pairing/DirectPath";

function ServerBinding({ ctx }: { ctx: PageContext }): JSX.Element {
  const copy = useCopy();
  const [busy, setBusy] = useState(false);
  const connection = ctx.snapshot.connection;
  const running = connection.kind === "connected" && connection.status.lifecycle === "running";
  const request = async (action: "paste" | "unbind"): Promise<void> => {
    setBusy(true);
    try {
      const result = await getApi().binding(action);
      if (!result.ok) ctx.toast(result.error.message, true);
      else if (result.data) ctx.toast(result.data);
    } catch {
      ctx.toast(copy("无法连接桌面应用，请重试。", "Could not reach the desktop app. Try again."), true);
    } finally { setBusy(false); }
  };
  return <section class="card row" data-testid="server-binding" aria-busy={busy}>
    <div class="grow">
      <h3>{copy("服务器绑定", "Server binding")}</h3>
      <p class="hint" role="status">{busy ? copy("正在处理，请稍候…", "Working…") : running
        ? copy("从控制台复制绑定链接，粘贴后核对服务器指纹和本机工作目录。", "Copy the binding link from the console, then paste it to review the fingerprint and local workspace.")
        : copy("请先完成本机设置并启动节点。", "Finish local setup and start the node first.")}</p>
    </div>
    <div class="row">
      <button type="button" class="btn" disabled={busy || !running} onClick={() => void request("paste")} data-testid="binding-paste">
        <Icon name="link"/>{copy("粘贴绑定链接", "Paste binding link")}
      </button>
      <button type="button" class="btn danger" disabled={busy || !running} onClick={() => void request("unbind")} data-testid="binding-remove">
        {copy("解除绑定", "Unbind")}
      </button>
    </div>
  </section>;
}

export function Devices({ ctx }: { ctx: PageContext }): JSX.Element | null {
 const t=useT(),copy=useCopy();const connection=ctx.snapshot.connection;
 const [query,setQuery]=useState("");const [filter,setFilter]=useState("all");const [panel,setPanel]=useState<"add"|"password"|"manual"|"documents">();const [selected,setSelected]=useState<string>();const [discoveryRevision,setDiscoveryRevision]=useState(0);
 const canPair=ctx.can("pair");const passwordAvailable=canPair&&connection.kind==="connected"&&connection.status.network.mode!=="local";const password=useResource(()=>passwordAvailable?getApi().getPairPassword():Promise.resolve({ok:false as const,error:{code:"not_implemented",message:"Pairing is unavailable"}}),[ctx.snapshot.selectedInstance,passwordAvailable]);
 if(connection.kind!=="connected")return null;
 const self=connection.peers.find(p=>p.self);const peers=sortPeers(connection.peers.filter(p=>!p.self));const stats=relayStats(peers);const online=peers.filter(p=>p.online).length;
 const rows=peers.filter(p=>(filter==="all"||(filter==="online"?p.online:!p.online))&&[p.name,p.display_name,p.os,...p.addrs,...p.tags].filter(Boolean).join(" ").toLowerCase().includes(query.toLowerCase()));
 const peer=peers.find(p=>(p.device_id||p.node_id||p.name)===selected);
 const local=connection.status.network.mode==="local";
 return <div class="page control-page device-manager" data-testid="page-devices">
  <PageHead title={copy("设备管理","Devices")} sub={copy("连接你的设备，让工作自由流转。","Connect your devices and keep work moving.")}><button type="button" class="btn primary" disabled={!canPair} onClick={()=>setPanel("add")} data-testid="device-add"><Icon name="plus"/>{copy("添加设备","Add device")}</button></PageHead>
  {!ctx.can("peers")&&<NotSupported what={t("nav.devices")}/>}
  <section class="local-device" data-testid="device-local"><div class="local-device-identity"><span class="local-device-icon"><Icon name="device"/></span><div><span class="eyebrow">{copy("本机设备","This device")}</span><h2>{self?.display_name||self?.name||connection.status.hostname} <Badge kind="info">{t("devices.self")}</Badge></h2><p class="hint">{self?.os||connection.status.os} · {self?.version||connection.status.control.kernel_version}{self?.device_id&&<> · <span class="mono" title={self.device_id}>{self.device_id.slice(0,16)}…</span></>}</p></div></div><div class="local-device-state"><div><span>{copy("设备状态","Status")}</span><strong><i/>{t("devices.online")}</strong></div>{passwordAvailable&&<div><span>{t("pair.passwordTitle")}</span><button type="button" class="text-button" onClick={()=>setPanel("password")} data-testid="device-password"><Icon name="shield"/>{password.resource.state==="ready"?password.resource.data.set?copy("已设置","Set"):copy("未设置","Not set"):copy("查看","View")}<Icon name="chevron"/></button></div>}<button type="button" class="icon-btn" onClick={()=>ctx.openSettings("node")} aria-label={copy("本机设备设置","Device settings")} data-testid="device-settings"><Icon name="sliders"/></button></div></section>
  {!getWebSession() && <ServerBinding ctx={ctx}/>}
  {canPair&&!local&&<Offers ctx={ctx}/>}
  {canPair&&!local&&<CloudflareTunnel ctx={ctx} defaultName={self?.name||connection.status.hostname}/>}
  {canPair&&!local&&<PathPriority ctx={ctx}/>}{canPair&&!local&&<DirectPath ctx={ctx}/>}
  <div class="devices-layout"><section class="device-list-region"><div class="section-title"><h2>{copy("我的设备","My devices")} <Badge>{peers.length}</Badge></h2><span class="device-connection-counts"><span>{t("devices.direct",{n:stats.direct})}</span><span>{t("devices.relayed",{n:stats.derp})}</span></span></div><div class="device-list-panel"><div class="device-list-toolbar"><div class="segs" role="group" aria-label={copy("筛选设备状态","Filter device status")}>{[["all",copy("全部","All"),peers.length],["online",t("devices.online"),online],["offline",t("devices.offline"),peers.length-online]].map(([id,label,n])=><button type="button" aria-pressed={filter===id} onClick={()=>setFilter(String(id))} data-testid={`devices-filter-${id}`}>{label} <small>{n}</small></button>)}</div><label class="device-search"><Icon name="search"/><input type="search" aria-label={copy("搜索设备","Search devices")} placeholder={copy("搜索设备…","Search devices…")} value={query} onInput={e=>setQuery(e.currentTarget.value)} data-testid="devices-search"/></label></div>
  {rows.length?<div class="device-rows" data-testid="peers-table"><div class="device-list-columns"><span>{copy("设备名称","Device")}</span><span>{t("col.connection")}</span><span>{t("col.status")}</span><span/></div>{rows.map(p=><button type="button" class="device-list-row" onClick={()=>setSelected(p.device_id||p.node_id||p.name)} data-testid={`peer-${p.name}`}><span class="device-row-name"><Icon name="device"/><span><strong>{p.display_name||p.name}</strong><small>{[p.os,p.version].filter(Boolean).join(" · ")}</small></span></span><span class="device-row-path"><span>{p.active_path?t(pathLabel(p.active_path)):"—"}</span><small>{connDetail(p,t)}</small></span><PeerStatus peer={p}/><Icon name="chevron"/></button>)}</div>:<div class="device-empty"><div class="empty-device-symbol"><Icon name="device"/></div><h3>{peers.length?copy("没有符合条件的设备","No matching devices"):copy("连接你的第一台设备","Connect your first device")}</h3><p>{peers.length?copy("调整搜索或筛选条件。","Try another search or filter."):copy("配对后，在这里查看设备状态与连接路径。","Pair a device to see its status and connection paths here.")}</p>{!peers.length&&canPair&&<button type="button" class="btn primary" onClick={()=>setPanel("add")}><Icon name="plus"/>{copy("添加设备","Add device")}</button>}</div>}
  <div class="device-list-foot"><Icon name="shield"/>{copy("仅显示已与本机配对的设备","Devices paired with this node")}</div></div></section><aside class="device-pairing-region"><div class="section-title"><h2>{copy("发现设备","Discover devices")}</h2></div>{canPair?<>{local?<section class="card" data-testid="pair-local-mode"><h2>{t("pair.localTitle")}</h2><p class="hint">{t("pair.localHint")}</p><button type="button" class="btn" onClick={()=>ctx.openSettings("node")} data-testid="pair-local-setup">{copy("设置网络","Configure network")}</button></section>:<PairDiscovery ctx={ctx} refreshKey={discoveryRevision}/>}<div class="pair-methods"><h3>{copy("通过其他方式连接","Other ways to connect")}</h3><button type="button" data-testid="device-method-manual" disabled={local} onClick={()=>setPanel("manual")}><Icon name="link"/><span><strong>{copy("输入设备地址","Enter device address")}</strong><small>{copy("使用地址与连接密码配对","Pair with an address and connection password")}</small></span><Icon name="chevron"/></button><button type="button" data-testid="device-method-documents" onClick={()=>setPanel("documents")}><Icon name="code"/><span><strong>{copy("使用配对文档","Use pairing document")}</strong><small>{copy("导入或导出设备配对信息","Import or export device pairing information")}</small></span><Icon name="chevron"/></button></div></>:<NotSupported what={t("pair.title")}/>}</aside></div>
  {panel&&<Dialog drawer title={panel==="add"?copy("添加设备","Add device"):panel==="password"?t("pair.passwordTitle"):panel==="manual"?t("pair.manualTitle"):t("pair.advancedTitle")} testid={`device-panel-${panel}`} onClose={()=>setPanel(undefined)}>{panel==="password"?<PairPassword ctx={ctx} onChanged={password.reload}/>:panel==="manual"?<PairManual ctx={ctx}/>:panel==="documents"?<PairDocuments ctx={ctx} expanded onImported={()=>setDiscoveryRevision(v=>v+1)}/>:<div class="add-device-methods"><p class="hint">{copy("选择连接方式，将另一台设备加入当前设备网络。","Choose how to pair another device.")}</p><button type="button" class="btn" onClick={()=>{setPanel(undefined);document.querySelector<HTMLElement>('[data-testid="pair-discovery"] button')?.focus();}}><Icon name="network"/>{copy("查看可发现的设备","Find discoverable devices")}</button><button type="button" class="btn" disabled={local} onClick={()=>setPanel("manual")}><Icon name="link"/>{copy("通过地址连接","Connect by address")}</button><button type="button" class="btn" onClick={()=>setPanel("documents")}><Icon name="code"/>{copy("使用配对文档","Use pairing document")}</button><hr/><button type="button" class="text-button" onClick={()=>setPanel("password")}>{copy("管理本机连接密码","Manage this device's password")}</button></div>}</Dialog>}
  {peer&&<Dialog drawer title={peer.display_name||peer.name} testid="device-details" onClose={()=>setSelected(undefined)}><PeerDetails peer={peer} ctx={ctx}/></Dialog>}
 </div>;
}
// The tailnet link is the only path whose direct/relay state the kernel reports. A Cloudflare tunnel or LAN
// path has no such reading, so it shows nothing instead of "Unknown".
const connDetail=(p:Peer,t:ReturnType<typeof useT>):string=>p.connection==="direct"?t("conn.direct"):p.connection==="derp"?t("conn.derp",{region:p.derp_region??"?"}):p.active_path==="cloudflare"||p.active_path==="direct"||p.active_path==="lan"?"":t("conn.unknown");
const pathLabel=(kind:"lan"|"tailnet"|"direct"|"cloudflare"):"mode.lan"|"mode.tailnet"|"mode.direct"|"mode.cloudflare"=>kind==="lan"?"mode.lan":kind==="cloudflare"?"mode.cloudflare":kind==="direct"?"mode.direct":"mode.tailnet";
// Stability reads loss and flaps, not latency: a random block shows up as drops, not as a slow link.
const pathStability=(q:NonNullable<Peer["paths"]>[number]["quality"]):"bad"|"fair"|"good"=>!q?"good":q.loss>=0.15||q.flaps>=3?"bad":q.loss>=0.03||q.flaps>=1?"fair":"good";
type PathQ=NonNullable<Peer["paths"]>[number]["quality"];
// A peer report arrives about every 15s and the kernel drops it after a minute; past half of that it is greyed as stale.
const PEER_STALE_MS=30_000;
function QualityRow({kind,address,q,stale}:{kind:"lan"|"tailnet"|"direct"|"cloudflare";address?:string;q:NonNullable<PathQ>;stale?:boolean}):JSX.Element{const t=useT();const level=pathStability(q);return <p class={stale?"mono hint":"mono"} data-testid={`path-quality-${kind}`}><Badge kind={stale?undefined:level==="bad"?"danger":level==="fair"?"warn":"ok"}>{t(`device.stability.${level}`)}</Badge> {t(pathLabel(kind))}{address&&` ${address}`} · {q.latency_ms>0?t("device.latencyMs",{n:Math.round(q.latency_ms)}):"—"} · {t("device.lossPct",{n:Math.round(q.loss*100)})}{q.flaps>0&&` · ${t("device.flaps",{n:q.flaps})}`}{q.score!==undefined&&` · ${t("device.score",{n:Math.round(q.score)})}`}</p>}
function PathQualityList({peer}:{peer:Peer}):JSX.Element|null{const t=useT();const out=(peer.paths??[]).filter(path=>path.quality);const incoming=peer.peer_paths??[];if(!out.length&&!incoming.length)return null;return <><dt>{t("device.pathQuality")}</dt><dd><div class="path-quality-columns"><div data-testid="path-quality-outgoing"><strong>{t("device.dir.outgoing")}</strong>{out.length?out.map(path=><QualityRow kind={path.kind} address={path.address} q={path.quality!}/>):<p class="hint">—</p>}</div><div data-testid="path-quality-incoming"><strong>{t("device.dir.incoming")}</strong>{incoming.length?incoming.map(item=><QualityRow kind={item.kind} q={item.quality} stale={Date.now()-Date.parse(item.received_at)>PEER_STALE_MS}/>):<p class="hint">{t("device.peerQualityNone")}</p>}</div></div></dd></>}
// Each live connection with the role this end plays on it: it dialed a client link and accepted a server link.
function LinksList({peer}:{peer:Peer}):JSX.Element|null{const t=useT();const links=peer.links??[];if(!links.length)return null;return <><dt>{t("device.links")}</dt><dd>{links.map(link=><p class="mono" data-testid={`link-${link.direction}`}><Badge kind={link.direction==="outgoing"?"info":undefined}>{t(link.direction==="outgoing"?"device.role.client":"device.role.server")}</Badge> {t(pathLabel(link.kind))} {link.address} · {t("device.sessions",{n:link.sessions})}{link.draining&&<> <Badge kind="warn">{t("device.link.draining")}</Badge></>}{link.suspect&&<> <Badge kind="warn">{t("device.link.suspect")}</Badge></>}</p>)}</dd></>}
function PeerStatus({peer:p}:{peer:Peer}):JSX.Element{const t=useT();return <span class="device-row-status">{p.connection_state==="unstable"?<Badge kind="warn">{t("device.unstable")}</Badge>:p.connection_state==="reconnecting"?<Badge kind="warn">{t("device.reconnecting")}</Badge>:p.connection_state==="identity_conflict"?<Badge kind="danger">{t("device.conflict")}</Badge>:<Badge kind={p.online?"ok":""}>{p.online?t("devices.online"):t("devices.offline")}</Badge>}</span>}
function PeerDetails({peer:p,ctx}:{peer:Peer;ctx:PageContext}):JSX.Element{const t=useT();const [revoke,setRevoke]=useState(false),[busy,setBusy]=useState(false),[draft,setDraft]=useState<string[]|null>(null);const when=ago(p.last_seen);const info=deviceInfoState(p);return <div class="device-details"><PeerStatus peer={p}/><dl class="overview-facts"><dt>{t("col.name")}</dt><dd>{p.name}</dd><dt>{t("col.addrs")}</dt><dd class="mono">{p.addrs.join(", ")||"—"}</dd><dt>{t("col.connection")}</dt><dd>{p.active_path&&<Badge kind="info">{t(pathLabel(p.active_path))}</Badge>} {connDetail(p,t)}{p.paths?.filter(path=>path.reachable&&path.kind!==p.active_path).map(path=><p class="hint">{t("device.standby",{path:t(pathLabel(path.kind))})}</p>)}</dd><LinksList peer={p}/><PathQualityList peer={p}/><dt>{t("pair.tags")}</dt><dd><p class="hint">{t("pair.tagsHint")}</p>{draft===null?<div class="row">{p.tags.map(tag=><Badge>{tag}</Badge>)}{lacksDeviceTag(p)&&<Badge kind="warn">{t("devices.noDeviceTag")}</Badge>}{p.device_id&&ctx.can("pair")&&<button type="button" class="btn" data-testid={`device-tags-edit-${p.name}`} onClick={()=>setDraft([...p.tags])}>{t("device.tagsEdit")}</button>}</div>:<fieldset>{PAIR_TAG_CHOICES.map(tag=><label class="check" key={tag}><input type="checkbox" checked={draft.includes(tag)} onChange={e=>{const on=(e.currentTarget as HTMLInputElement).checked;setDraft(cur=>on?[...(cur??[]),tag]:(cur??[]).filter(x=>x!==tag))}}/><span>{tag}</span></label>)}{p.tags.some(x=>!draft.includes(x))&&<p class="hint">{t("device.tagsNarrowHint")}</p>}<div class="row"><button type="button" class="btn primary" disabled={busy||draft.length===0} data-testid={`device-tags-save-${p.name}`} onClick={()=>{setBusy(true);void getApi().setDeviceTags(p.device_id!,draft).then(result=>{setBusy(false);if(result.ok)setDraft(null);ctx.toast(result.ok?t("device.tagsSaved"):result.error.message,!result.ok)})}}>{t("device.tagsSave")}</button><button type="button" class="btn" disabled={busy} onClick={()=>setDraft(null)}>{t("device.tagsCancel")}</button></div></fieldset>}</dd><dt>{t("col.lastSeen")}</dt><dd title={formatTime(p.last_seen)}>{when?t(`ago.${when.unit}`,{n:when.n}):"—"}</dd></dl>{p.device_id&&<p class="hint mono">{p.device_id}</p>}{info==="pending"&&<p class="hint">{t("devices.infoPending")}</p>}{info==="failed"&&<p class="hint" data-testid={`peer-info-${p.name}`}>{p.info?.error}</p>}{p.device_id&&ctx.can("pair")&&<Share peer={p} ctx={ctx}/>}{p.device_id&&ctx.can("pair")&&<button type="button" class="btn danger" data-testid={`device-revoke-${p.name}`} onClick={()=>setRevoke(true)}>{t("device.revoke")}</button>}{revoke&&<Confirm danger title={t("device.revoke")} confirmLabel={t("device.revoke")} body={t("device.revokeHint",{name:p.display_name||p.name})} busy={busy} onCancel={()=>setRevoke(false)} onConfirm={()=>{setBusy(true);void getApi().revokeDevice(p.device_id!).then(result=>{setBusy(false);setRevoke(false);ctx.toast(result.ok?t("device.revoked"):result.error.message,!result.ok)})}}/>}</div>}
