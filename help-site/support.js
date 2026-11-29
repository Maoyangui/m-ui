(function(){
 'use strict';
 // m-ui 帮助站右下角的「m-ui AI 客服」:入口 + 对话小窗。由订阅站 godusevpn.org 的客服小窗生成(tools/mk-help-widget.mjs),界面和用法一样;
 // 回答由订阅站的接口给(跨域请求,不带任何凭据),用的是《m-ui 手册》。订阅站后台「客服 → 回答渠道」里没打开「帮助页」时,页面上什么都不加。
 // - 整个界面放在 Shadow DOM 里:帮助页的样式进不来,这里的样式也出不去。
 // - 对话存在这个标签页的 sessionStorage 里(关掉标签页就没了);后端只按回合暂存回答半小时,刷新 / 断网后接着取。
 // - 可以连着发,等说完再一起回;回答中不能停;写完整条一起出现。
 // - 订阅链接、节点链接、很长的密钥样字符串在发出去之前先抹掉;回答按纯文字画,只有白名单里的网址才做成链接。
 // 代理面板的帮助视图(?view=reseller)不出入口:那是给代理看的精简说明。
 if(window.GVSupport||window.parent!==window)return;
 if(/[?&]view=reseller(?:&|$)/.test(location.search))return;
 // 页面自带的安全策略不许联网(connect-src 'none',交互演示那一页就是)的地方,入口出了也连不上接口,不出
 var metaPolicy=document.querySelector('meta[http-equiv="Content-Security-Policy" i]');
 if(metaPolicy&&/connect-src\s+'none'/i.test(metaPolicy.getAttribute('content')||''))return;
 var API='https://godusevpn.org/api/support/',GROUP='https://t.me/godusevpncn',EMAIL='',MAX_INPUT=1500,KEEP=24,CFG_KEY='mui_help_cfg',CHAT_KEY='mui_help_chat',CFG_TTL=600000;
 // 回答里能点的 t.me 链接只有两条(别的 t.me 照旧只当文字):机器人私聊的免费试用(配置里的 trialBot,https://t.me/<它>?start=trial,试用开着才有)、
 // 人工客服的 Telegram 账号(配置里的 humanTg,https://t.me/<它>)
 var TRIAL_BOT='',HUMAN_TG='',BOT_RE=/^[A-Za-z][A-Za-z0-9_]{4,63}$/,HANDLE_RE=/^[A-Za-z][A-Za-z0-9_]{3,31}$/;
 // 试用链接每天几点换(配置里的 trialAt,北京时间;后台关了每天换就是空的)。入口旁的提示(用户 11-28 定):这个标签页里第一次打开页面时,页面开 1.2 秒后出现、3 秒后自动消失;
 // 之后换页、刷新都不再出(记在 sessionStorage),关掉标签页再打开会再出 3 秒;先打开了客服就不用再提示。页面是在后台标签页里打开的、或者到点时切到了后台,等切过来看得到了再开始算
 var TRIAL_AT='',AT_RE=/^([01][0-9]|2[0-3]):[0-5][0-9]$/,TIP_SEEN='mui_help_tip_seen',TIP_DELAY=1200,TIP_MS=3000;
 var TEXT={"zh-Hans":{"open":"m-ui AI 客服","move":"按住可拖到别处","close":"收起","title":"m-ui AI 客服","sub":["疑问解答，交流进 ","Telegram 群",""],"hello":"你好，我是 m-ui 的 AI 客服。安装、线路、上游、用户与订阅、证书、多服务器、排障，面板上的问题都可以直接问我。","chips":["怎么安装面板？","怎么建第一条线路？","客户端连不上怎么排查？","怎么接入一台副机？"],"trialChip":"领取免费试用节点","tip":"免费试用节点","trialA":"可以免费试用，打开 {url} 就能领取订阅链接。试用链接和流量是大家共用的，每天北京时间 {time} 换新，换了之后再点「免费试用」领新的就行。","trialA0":"可以免费试用，打开 {url} 就能领取订阅链接。试用链接和流量是大家共用的。","ph":"输入你的问题…","send":"发送","attach":"截图 / 日志","attachTip":"添加截图或日志文件（也可以直接拖进来，或粘贴截图）","drop":"松开即可添加","dropSub":"截图、图片或日志文件，最多 4 个","remove":"移除","view":"查看大图","closeView":"关闭","tooMany":"一次最多 4 个附件","tooBig":"「{name}」太大了（图片最大 10 MB、日志 2 MB）","badType":"只能添加图片或日志文本","fileWord":"文件","imageWord":"图片","fresh":"新对话","hidden":"已自动隐藏消息里的订阅链接 / 节点链接 / 密钥，它们不会被发送。","retry":"重试","e":{"SUPPORT_TOO_FAST":"发送得太快了，请稍等片刻再试。","SUPPORT_DAILY_LIMIT":"今天的提问次数已用完。还需要帮助的话，可以到 Telegram 群里问。","SUPPORT_BUSY":"当前咨询的人较多，请稍后再试，或者到 Telegram 群里问。","SUPPORT_DISABLED":"AI 客服暂时不可用，可以到 Telegram 群里问。","SUPPORT_MESSAGE_TOO_LONG":"内容太长了，请精简到 1500 字以内再发。","NETWORK":"网络连接不上，请检查网络后重试。","DEFAULT":"暂时没能得到回复，请重试。多次失败可以到 Telegram 群里问。"}},"en":{"open":"m-ui AI assistant","move":"drag to move","close":"Close","title":"m-ui AI assistant","sub":["Answers here · chat in the ","Telegram group",""],"hello":"Hi, this is the m-ui AI assistant. Ask me anything about the panel: installing, lines, upstreams, users and subscriptions, certificates, multiple servers, troubleshooting.","chips":["How do I install the panel?","How do I create my first line?","A client cannot connect — where do I look?","How do I add another server?"],"trialChip":"Get a free node trial","tip":"Free trial","trialA":"Yes, you can try it free: open {url} to get a subscription link. The trial link and its data are shared by everyone and change every day at {time} (Beijing time); after that, tap \"Free trial\" again for a new one.","trialA0":"Yes, you can try it free: open {url} to get a subscription link. The trial link and its data are shared by everyone.","ph":"Type your question…","send":"Send","attach":"Screenshot / log","attachTip":"Attach a screenshot or log file (you can also drag it in or paste a screenshot)","drop":"Drop to attach","dropSub":"Screenshots, images or log files, up to 4","remove":"Remove","view":"View larger","closeView":"Close","tooMany":"Up to 4 attachments at a time","tooBig":"\"{name}\" is too large (images up to 10 MB, logs 2 MB)","badType":"Only images or text logs","fileWord":"File","imageWord":"Image","fresh":"New chat","hidden":"Subscription links, node links and keys in your message were hidden automatically and are not sent.","retry":"Retry","e":{"SUPPORT_TOO_FAST":"You're sending messages too quickly. Please wait a moment.","SUPPORT_DAILY_LIMIT":"You've reached today's question limit. If you still need help, ask in the Telegram group.","SUPPORT_BUSY":"The assistant is busy right now. Please try again later, or ask in the Telegram group.","SUPPORT_DISABLED":"The assistant is unavailable right now. You can ask in the Telegram group.","SUPPORT_MESSAGE_TOO_LONG":"That message is too long. Please keep it under 1,500 characters.","NETWORK":"Can't reach the server. Check your connection and try again.","DEFAULT":"No reply came back. Please try again. If it keeps failing, ask in the Telegram group."}}};
 var MASK={'zh-Hans':['[长串内容已隐藏]','[订阅链接已隐藏]','[节点链接已隐藏]','[长串内容已隐藏]'],en:['[long string hidden]','[subscription link hidden]','[node link hidden]','[long string hidden]']};
 var SAFE_HOSTS=['help.godusevpn.org','godusevpn.org','www.godusevpn.org','github.com','maoyangui.github.io','raw.githubusercontent.com'];
 var CSS=':host{all:initial;position:fixed;right:0;bottom:0;width:0;height:0;z-index:990;font-family:Inter,"Segoe UI Variable","Segoe UI","PingFang SC","Microsoft YaHei UI","Microsoft YaHei",system-ui,sans-serif;--bg:#131b26;--raise:#1d2936;--text:#eef4fc;--muted:#a3b3c7;--line:#2c3a4b;--link:#9bcbff;--brand:#2f7df0;--brand-2:#4a8ff5;--shadow:0 18px 60px rgba(0,0,0,.55),0 2px 10px rgba(0,0,0,.35);--tip-bg:#1b2737;--tip-line:#354860;--tip-shadow:0 10px 26px rgba(0,0,0,.42),0 2px 6px rgba(0,0,0,.28);color-scheme:dark}'
 +':host([data-theme=light]){--bg:#fff;--raise:#f0f4f9;--text:#17263a;--muted:#5a6b80;--line:#d9e2ec;--link:#1f62ad;--shadow:0 18px 60px rgba(23,38,58,.22),0 2px 10px rgba(23,38,58,.12);--tip-bg:#fff;--tip-line:#dbe6f2;--tip-shadow:0 10px 26px rgba(23,38,58,.14),0 2px 6px rgba(23,38,58,.08);color-scheme:light}'
 +'*{box-sizing:border-box}[hidden]{display:none!important}button{font:inherit;color:inherit;cursor:pointer;-webkit-tap-highlight-color:transparent;touch-action:manipulation}'
 +'.launcher{position:fixed;right:20px;bottom:calc(20px + env(safe-area-inset-bottom,0px));width:56px;height:56px;border:0;border-radius:50%;padding:0;display:grid;place-items:center;background:var(--brand);color:#fff;box-shadow:0 8px 24px rgba(21,74,156,.45),0 2px 6px rgba(0,0,0,.25);transition:transform .16s ease,background .16s ease,opacity .16s ease;touch-action:none;-webkit-user-select:none;user-select:none;-webkit-touch-callout:none}'
 // 位置由脚本算好:贴哪条边就按离那条边多远来放(--ll / --lr 左右、--lt / --lb 上下;默认右下角,拖过就是拖到的地方)。
 // 拖的时候用位移(--dx / --dy)跟手,松手后滑到边上
 +'.placed .launcher{left:var(--ll,auto);right:var(--lr,20px);top:var(--lt,auto);bottom:var(--lb,20px)}.snap .launcher{transition:transform .24s cubic-bezier(.2,.8,.3,1),background .16s ease,opacity .16s ease}'
 +'.dragging .launcher,.dragging .launcher:hover,.dragging .launcher:active{transition:none;transform:translate(var(--dx,0px),var(--dy,0px)) scale(1.07);cursor:grabbing;box-shadow:0 14px 34px rgba(21,74,156,.5),0 4px 10px rgba(0,0,0,.3)}'
 +'.probe{position:fixed;left:0;top:0;width:0;height:0;visibility:hidden;pointer-events:none;padding:env(safe-area-inset-top,0px) env(safe-area-inset-right,0px) env(safe-area-inset-bottom,0px) env(safe-area-inset-left,0px)}'
 +'.launcher:hover{background:var(--brand-2);transform:translateY(-2px)}.launcher:active{transform:scale(.96)}.launcher:focus-visible{outline:2px solid #fff;outline-offset:3px;box-shadow:0 0 0 5px var(--brand),0 8px 24px rgba(21,74,156,.45)}'
 +'.launcher svg{position:absolute;width:26px;height:26px;transition:opacity .16s ease,transform .2s ease}.launcher .ic-close{opacity:0;transform:rotate(-45deg) scale(.7)}.open .launcher .ic-chat{opacity:0;transform:rotate(45deg) scale(.7)}.open .launcher .ic-close{opacity:1;transform:none}'
 +'.panel{position:fixed;left:var(--pl,auto);right:var(--pr,20px);top:var(--pt,auto);bottom:var(--pb,88px);width:var(--pw,384px);max-width:calc(100vw - 32px);height:var(--ph,620px);display:flex;flex-direction:column;overflow:hidden;background:var(--bg);color:var(--text);border:1px solid var(--line);border-radius:16px;box-shadow:var(--shadow);font-size:14.5px;line-height:1.6;transform-origin:var(--po,100% 100%);opacity:0;transform:translate(var(--pdx,0px),var(--pdy,10px)) scale(.97);transition:opacity .16s ease,transform .18s cubic-bezier(.2,.8,.3,1)}'
 +'.open .panel{opacity:1;transform:none}.dragging.open .panel{opacity:0;pointer-events:none}'
 +'.head{display:flex;align-items:center;gap:10px;padding:12px 10px 12px 14px;border-bottom:1px solid var(--line);flex:0 0 auto}'
 +'.avatar{flex:0 0 36px;width:36px;height:36px;border-radius:50%;display:grid;place-items:center;background:var(--raise);border:1px solid var(--line);overflow:hidden}.avatar img{width:24px;height:24px;display:block}'
 +'.who{flex:1 1 auto;min-width:0;display:flex;flex-direction:column;gap:1px}.who strong{font-size:15px;font-weight:650;line-height:1.3;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.who small{font-size:12px;color:var(--muted);line-height:1.35;overflow-wrap:anywhere}.who small a{color:inherit;text-decoration:underline;text-underline-offset:2px;border-radius:3px}.who small a:hover{color:var(--link)}'
 +'.icon{flex:0 0 36px;width:36px;height:36px;border:0;border-radius:9px;background:transparent;color:var(--muted);display:grid;place-items:center;padding:0}.icon:hover{background:var(--raise);color:var(--text)}.icon:focus-visible,.send:focus-visible,.chip:focus-visible,.retry:focus-visible,a:focus-visible{outline:2px solid var(--link);outline-offset:2px}.icon svg{width:19px;height:19px}.icon[disabled]{opacity:.4;cursor:default}'
 +'.log{flex:1 1 auto;min-height:0;overflow-y:auto;overscroll-behavior:contain;padding:14px 14px 6px;display:flex;flex-direction:column;gap:10px;scrollbar-width:thin;scrollbar-color:var(--line) transparent}.log:focus{outline:none}'
 +'.msg{max-width:88%;padding:9px 12px;border-radius:14px;overflow-wrap:anywhere;word-break:break-word}.msg.bot{align-self:flex-start;background:var(--raise);border-bottom-left-radius:5px}.msg.me{align-self:flex-end;background:var(--brand);color:#fff;border-bottom-right-radius:5px;white-space:pre-wrap}'
 +'.msg p{margin:0}.msg p+p,.msg p+.li,.msg .li+p{margin-top:7px}.msg .li{display:flex;gap:6px;margin-top:3px}.msg .li>b{flex:0 0 auto;min-width:1.2em;font-weight:600;color:var(--muted);text-align:right}.msg .li>span{flex:1 1 auto;min-width:0}'
 +'.msg strong{font-weight:650}.msg code{font-family:Consolas,"SFMono-Regular",Menlo,monospace;font-size:.92em;padding:1px 5px;border-radius:5px;background:rgba(127,150,180,.2)}.msg a{color:var(--link);text-decoration:underline;text-underline-offset:2px}'
 +'.msg.notice{align-self:stretch;max-width:none;background:transparent;border:1px dashed var(--line);color:var(--muted);font-size:13px;padding:8px 11px}.msg.notice.err{border-style:solid;border-color:rgba(232,120,120,.55);color:var(--text)}'
 +'.retry{margin-left:8px;padding:2px 10px;border-radius:999px;border:1px solid var(--line);background:var(--raise);font-size:12.5px}.retry:hover{border-color:var(--link)}'
 +'.dots{display:inline-flex;gap:4px;align-items:center;height:1.6em}.dots i{width:6px;height:6px;border-radius:50%;background:var(--muted);animation:gvs-b 1.1s infinite ease-in-out}.dots i:nth-child(2){animation-delay:.15s}.dots i:nth-child(3){animation-delay:.3s}@keyframes gvs-b{0%,80%,100%{opacity:.35;transform:translateY(0)}40%{opacity:1;transform:translateY(-3px)}}'
 +'.chips{display:flex;flex-wrap:wrap;gap:7px;margin-top:2px}.chip{padding:6px 11px;border-radius:999px;border:1px solid var(--line);background:transparent;font-size:13px;line-height:1.4;text-align:left;color:var(--text)}.chip:hover{border-color:var(--link);background:var(--raise)}'
 +'.composer{flex:0 0 auto;display:flex;align-items:flex-end;gap:8px;margin:8px 12px calc(12px + env(safe-area-inset-bottom,0px));padding:6px 6px 6px 12px;border:1px solid var(--line);border-radius:14px;background:var(--bg)}.composer:focus-within{border-color:var(--brand)}'
 +'textarea{flex:1 1 auto;min-width:0;border:0;outline:0;resize:none;background:transparent;color:inherit;font:inherit;font-size:16px;line-height:1.5;padding:5px 0;max-height:120px;overflow-y:auto}textarea::placeholder{color:var(--muted);opacity:.85}'
 +'@media (min-width:641px) and (pointer:fine){textarea{font-size:14.5px}}'
 +'.send{flex:0 0 34px;width:34px;height:34px;border:0;border-radius:10px;background:var(--brand);color:#fff;display:grid;place-items:center;padding:0;transition:opacity .12s ease,background .12s ease}.send:hover{background:var(--brand-2)}.send[disabled]{opacity:.38;cursor:default}.send svg{width:18px;height:18px}'
 // 附件(用户 11-28):输入框上方一排细行 —— 回形针 +「截图 / 日志」;加进来的附件要轻、要小:图片 34px 小方图(右上角小 ×,点图放大),
 // 日志 / zip 细小卡片只显示名字(中间省略、保留扩展名);拖文件进对话窗时整窗一圈虚线提示;发出去的图片 64px 小方图、点开全屏放大
 +'.tools{flex:0 0 auto;display:flex;flex-wrap:wrap;align-items:center;gap:7px;margin:6px 12px 0;min-height:30px}'
 +'.attach{flex:0 0 auto;display:inline-flex;align-items:center;gap:5px;height:28px;padding:0 9px 0 7px;border:0;border-radius:8px;background:transparent;color:var(--muted);font-size:12.5px;line-height:1;white-space:nowrap}.attach:hover{background:var(--raise);color:var(--text)}.attach svg{width:16px;height:16px;flex:0 0 16px}.has-files .attach{padding:0 6px}.has-files .attach span{display:none}'
 +'.attach:focus-visible,.att button:focus-visible,.pv:focus-visible,.zoom .x:focus-visible{outline:2px solid var(--link);outline-offset:2px}'
 +'.att{flex:0 1 auto;position:relative;display:inline-flex;align-items:center;gap:5px;height:26px;min-width:0;max-width:190px;padding:0 21px 0 7px;border:1px solid var(--line);border-radius:7px;background:var(--raise);font-size:12px;line-height:1;color:var(--text)}.att>svg{flex:0 0 13px;width:13px;height:13px;color:var(--link)}.att .nm{min-width:0;overflow:hidden;white-space:nowrap;text-overflow:ellipsis}'
 +'.att .rm{position:absolute;right:2px;top:50%;transform:translateY(-50%);width:18px;height:18px;border:0;border-radius:5px;background:transparent;color:var(--muted);display:grid;place-items:center;padding:0}.att .rm:hover{background:var(--line);color:var(--text)}.att .rm svg{width:10px;height:10px}'
 +'.att.pic{width:34px;height:34px;max-width:none;padding:0;border-radius:8px}.att.pic .view{display:grid;place-items:center;width:100%;height:100%;padding:0;border:0;border-radius:7px;overflow:hidden;background:transparent;color:var(--muted);cursor:zoom-in}.att.pic .view img{display:block;width:100%;height:100%;object-fit:cover}.att.pic .view svg{width:15px;height:15px}'
 +'.att.pic .rm{top:-6px;right:-6px;transform:none;width:17px;height:17px;border-radius:50%;background:var(--muted);color:var(--bg);box-shadow:0 0 0 2px var(--bg)}.att.pic .rm:hover{background:var(--text);color:var(--bg)}.att.pic .rm svg{width:9px;height:9px}'
 +'.tools .warn{flex:1 1 100%;font-size:12px;line-height:1.4;color:#e58b8b}:host([data-theme=light]) .tools .warn{color:#c0392b}'
 +'.drop{position:absolute;inset:8px;z-index:3;display:none;flex-direction:column;align-items:center;justify-content:center;gap:6px;border:2px dashed var(--brand);border-radius:12px;background:var(--bg);color:var(--text);text-align:center;pointer-events:none}.drop svg{width:30px;height:30px;color:var(--link)}.drop strong{font-size:15px;font-weight:650}.drop small{font-size:12.5px;color:var(--muted)}.dropping .drop{display:flex}'
 +'.msg .atts{display:flex;flex-wrap:wrap;gap:5px}.msg .atts+span{display:block;margin-top:7px}.msg.me.bare{padding:0;background:transparent}.msg.me.bare .atts{justify-content:flex-end}'
 +'.pv{display:block;width:64px;height:64px;padding:0;border:0;border-radius:9px;overflow:hidden;background:rgba(127,150,180,.22);cursor:zoom-in}.pv img{display:block;width:100%;height:100%;object-fit:cover}'
 +'.msg .atts .file{display:inline-flex;align-items:center;gap:5px;max-width:190px;height:26px;padding:0 8px;border-radius:7px;background:rgba(255,255,255,.16);font-size:12px;line-height:1}.msg .atts .file svg{flex:0 0 13px;width:13px;height:13px}.msg .atts .file span{min-width:0;overflow:hidden;white-space:nowrap}'
 +'.msg.me.bare .atts .file{background:var(--raise);color:var(--text);border:1px solid var(--line)}.msg.me.bare .atts .file svg{color:var(--link)}'
 +'.zoom{position:fixed;inset:0;z-index:10;display:flex;align-items:center;justify-content:center;padding:calc(56px + env(safe-area-inset-top,0px)) 20px calc(24px + env(safe-area-inset-bottom,0px));background:rgba(8,12,18,.88);cursor:zoom-out}.zoom img{max-width:100%;max-height:100%;border-radius:8px;object-fit:contain;background:#fff;box-shadow:0 12px 40px rgba(0,0,0,.5);cursor:default}'
 +'.zoom .x{position:absolute;top:calc(12px + env(safe-area-inset-top,0px));right:12px;width:38px;height:38px;border:0;border-radius:50%;background:rgba(255,255,255,.14);color:#fff;display:grid;place-items:center;padding:0}.zoom .x:hover{background:rgba(255,255,255,.26)}.zoom .x svg{width:18px;height:18px}'
 // 手机、横屏的矮屏:对话窗铺满,入口在打开时收起来
 +'@media (max-width:640px),(max-height:520px){.launcher{right:16px;bottom:calc(16px + env(safe-area-inset-bottom,0px));width:52px;height:52px}.open .launcher{opacity:0;pointer-events:none}'
 +'.panel{left:0;right:0;top:var(--top,0px);bottom:auto;width:auto;max-width:none;height:var(--vh,100%);border:0;border-radius:0;transform-origin:50% 100%;transform:translateY(16px)}.head{padding-top:calc(12px + env(safe-area-inset-top,0px))}.msg{max-width:90%}}'
 // 入口旁的「免费试用节点」小提示(用户 11-28 定):只是提示、不是按钮(光标不变、悬停不变、点了没反应),出现 3 秒自动消失。
 // 胶囊形,左头是主色圆底的票券图标、和入口的圆呼应,朝入口那头有个小尖指着入口;入口贴哪边就在它里侧、上下居中;出现时从入口那侧轻轻弹出,图标外圈闪一下
 +'.tip{position:fixed;top:var(--tt,auto);left:var(--tl,auto);right:var(--tr,auto);display:flex;align-items:center;gap:8px;height:34px;max-width:calc(100vw - 100px);padding:0 14px 0 6px;border-radius:999px;background:var(--tip-bg);color:var(--text);border:1px solid var(--tip-line);box-shadow:var(--tip-shadow);font-size:13px;line-height:1;font-weight:500;letter-spacing:.01em;white-space:nowrap;cursor:default;-webkit-user-select:none;user-select:none;opacity:0;visibility:hidden;transform:translate(var(--tx,8px),-50%) scale(.94);transform-origin:var(--to,100%) 50%;transition:opacity .2s ease,transform .2s ease,visibility 0s linear .2s}'
 +'.tip.on{opacity:1;visibility:visible;transform:translate(0,-50%) scale(1);transition:opacity .2s ease,transform .32s cubic-bezier(.2,.9,.3,1.25),visibility 0s}'
 +'.tip span{min-width:0;overflow:hidden;text-overflow:ellipsis}.tip i{display:grid;place-items:center;width:22px;height:22px;flex:0 0 22px;border-radius:50%;background:linear-gradient(140deg,var(--brand-2),var(--brand));color:#fff}.tip i svg{width:13px;height:13px}'
 +'.tip.on i{animation:gvs-tip-ping 1.2s ease-out .3s 1}@keyframes gvs-tip-ping{0%{box-shadow:0 0 0 0 rgba(74,143,245,.55)}100%{box-shadow:0 0 0 8px rgba(74,143,245,0)}}'
 +'.tip:after{content:"";position:absolute;top:50%;right:-4px;width:8px;height:8px;background:var(--tip-bg);border-top:1px solid var(--tip-line);border-right:1px solid var(--tip-line);border-radius:0 2px 0 0;transform:translateY(-50%) rotate(45deg)}'
 +'[data-side=left] .tip{--tx:-8px;--to:0%}[data-side=left] .tip:after{right:auto;left:-4px;border:0;border-bottom:1px solid var(--tip-line);border-left:1px solid var(--tip-line);border-radius:0 0 0 2px}.open .tip,.dragging .tip,.snap .tip{opacity:0;visibility:hidden}'
 // 「领取免费试用节点」这个预设问题:带同一个票券图标、描主色的边,和入口旁的提醒对得上
 +'.chip.trial{display:inline-flex;align-items:center;gap:6px;border-color:var(--link);color:var(--link)}.chip.trial svg{width:15px;height:15px;flex:0 0 15px}'
 +'@media (max-width:640px),(max-height:520px){.tip{height:32px;font-size:12.5px;padding:0 13px 0 5px}}'
 +'@media (prefers-reduced-motion:reduce){.panel,.launcher,.launcher svg,.snap .launcher,.tip,.tip.on{transition:none}.tip.on i,.dots i{animation:none}}';
 var ICONS={
  chat:'<svg class="ic-chat" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20.5 11.6a8.1 8.1 0 0 1-11.8 7.2L4 20l1.3-4.4A8.1 8.1 0 1 1 20.5 11.6Z"/><path d="M8.8 10.5h6.4M8.8 13.6h4"/></svg>',
  close:'<svg class="ic-close" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6.5 6.5l11 11M17.5 6.5l-11 11"/></svg>',
  down:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6.5 6.5l11 11M17.5 6.5l-11 11"/></svg>',
  fresh:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 20h8"/><path d="M16.4 3.6a2.1 2.1 0 0 1 3 3L8 18l-4 1 1-4Z"/></svg>',
  ticket:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2 9a3 3 0 0 1 0 6v2a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-2a3 3 0 0 1 0-6V7a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2Z"/><path d="M13 5v2"/><path d="M13 17v2"/><path d="M13 11v2"/></svg>',
  clip:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>',
  doc:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M16 13H8"/><path d="M16 17H8"/><path d="M10 9H8"/></svg>',
  zip:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7Z"/><path d="M14 2v4a2 2 0 0 0 2 2h4"/><path d="M10 6h1"/><path d="M10 10h1"/><path d="M10 14h1"/><rect x="9" y="17" width="3" height="3" rx=".5"/></svg>',
  image:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect width="18" height="18" x="3" y="3" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.1-3.1a2 2 0 0 0-2.8 0L6 21"/></svg>',
  upload:'<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><path d="m17 8-5-5-5 5"/><path d="M12 3v12"/></svg>',
  send:'<svg class="ic-send" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 19V5M6 11l6-6 6 6"/></svg>'
 };

 function lang(){var v=String(document.documentElement.lang||'en').toLowerCase();return /^zh/.test(v)?'zh-Hans':'en';}
 function store(key,value){try{if(value===undefined){var raw=sessionStorage.getItem(key);return raw?JSON.parse(raw):null;}if(value===null)sessionStorage.removeItem(key);else sessionStorage.setItem(key,JSON.stringify(value));}catch(_){}return null;}
 // 和服务器同一套规则(服务器还会再抹一遍)。不用后行断言:旧版 Safari 不认。
 function redact(text,words){
  var out=String(text).replace(/\b(?:vless|vmess|trojan|ss|ssr|hysteria2?|hy2|tuic|anytls|socks5?|wireguard|naive\+https|godusevpn|clash|sing-box|shadowrocket|sub):\/\/[^\s<>"'`]+/gi,words[2]);
  out=out.replace(/\bhttps?:\/\/[^\s<>"'`]+/gi,function(url){var u;try{u=new URL(url);}catch(_){return url;}var tail=u.pathname+u.search+u.hash,secret=/[?&#](?:token|key|sub|order|orderid|order_id|url)=/i.test(tail);if(SAFE_HOSTS.indexOf(u.hostname.toLowerCase())>=0&&!secret)return url;return /[A-Za-z0-9_-]{16,}/.test(tail)||secret||/\/sub(?:scribe|scription)?\//i.test(tail)?words[1]:url;});
  out=out.replace(/(^|[^A-Za-z0-9])([A-Za-z0-9]{32})(?![A-Za-z0-9])/g,function(all,lead,id){return /[A-Za-z]/.test(id)&&/[0-9]/.test(id)?lead+words[0]:all;});
  return out.replace(/[A-Za-z0-9+\/_-]{120,}={0,2}/g,words[3]);
 }
 function el(tag,cls,text){var n=document.createElement(tag);if(cls)n.className=cls;if(text!==undefined&&text!==null)n.textContent=text;return n;}
 // 客服的回答:段落、编号 / 圆点列表、**粗体**、`代码`、白名单里的链接和客服邮箱。其余一律当文字。
 function inline(parent,text){
  // 依次认:[文字](网址)、<网址>、**粗体**、`代码`、裸网址、邮箱、@账号。网址只认网址里合法的 ASCII 字符:中文句子没有空格,
  // 以前「https://godusevpn.org/，拉到首页底部…」整句都被当成网址(用户 11-28 截图);碰到中文、全角标点就停
  var re=/(\[[^\]\n]{1,80}\]\(https?:\/\/[A-Za-z0-9\-._~:\/?#@!$&*+,;=%]+\)|<https?:\/\/[A-Za-z0-9\-._~:\/?#@!$&*+,;=%]+>|\*\*[^*\n]+\*\*|`[^`\n]+`|https?:\/\/[A-Za-z0-9\-._~:\/?#@!$&*+,;=%]+|[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}|@[A-Za-z][A-Za-z0-9_]{3,63})/g,last=0,m;
  // 白名单里的 https 网址才做成链接;别的网址只当文字(不让人点到不认识的地方)
  var link=function(url,label){
   var host='';try{host=new URL(url).hostname.toLowerCase();}catch(_){}
   var trial=url.toLowerCase()===GROUP;
   if((SAFE_HOSTS.indexOf(host)<0&&!trial)||!/^https:/.test(url)){parent.appendChild(document.createTextNode(label&&label!==url?label+' '+url:url));return;}
   var a=el('a','',label||url.replace(/^https:\/\//,'').replace(/\/$/,''));a.href=url;if(host!=='help.godusevpn.org'){a.target='_blank';a.rel='noopener noreferrer';}parent.appendChild(a);
  };
  while((m=re.exec(text))){
   if(m.index>last)parent.appendChild(document.createTextNode(text.slice(last,m.index)));
   var part=m[0];
   if(part[0]==='['){var cut=part.indexOf('](');link(part.slice(cut+2,-1),part.slice(1,cut));}
   else if(part[0]==='<')link(part.slice(1,-1));
   else if(part.slice(0,2)==='**')parent.appendChild(el('strong','',part.slice(2,-2)));
   else if(part[0]==='`')parent.appendChild(el('code','',part.slice(1,-1)));
   else if(part[0]==='@'){var name=part.slice(1).toLowerCase(),before=m.index?text.charAt(m.index-1):'',to=HUMAN_TG&&name===HUMAN_TG.toLowerCase()?HUMAN_TG:TRIAL_BOT&&name===TRIAL_BOT.toLowerCase()?TRIAL_BOT:'';if(to&&!/[A-Za-z0-9_.]/.test(before)){var at=el('a','',part);at.href='https://t.me/'+to;at.target='_blank';at.rel='noopener noreferrer';parent.appendChild(at);}else parent.appendChild(document.createTextNode(part));}
   else if(part.indexOf('@')>0&&part.indexOf('://')<0){parent.appendChild(document.createTextNode(part));}
   else{var clean=part.replace(/[.,;:!?。，；：！？、）」』]+$/,''),rest=part.slice(clean.length);link(clean);if(rest)parent.appendChild(document.createTextNode(rest));}
   last=m.index+part.length;
  }
  if(last<text.length)parent.appendChild(document.createTextNode(text.slice(last)));
 }
 function rich(node,text){
  node.textContent='';var lines=String(text).replace(/\r/g,'').split('\n'),para=null;
  for(var i=0;i<lines.length;i++){
   var line=lines[i].replace(/^#{1,6}\s+/,'').replace(/\s+$/,''),item=/^\s*(\d{1,2}[.)、]|[-*•·])\s+(.*)$/.exec(line);
   if(!line.trim()){para=null;continue;}
   if(item){var row=el('div','li');row.appendChild(el('b','',/^\d/.test(item[1])?item[1].replace(/[)、]$/,'.'):'•'));var body=el('span');inline(body,item[2]);row.appendChild(body);node.appendChild(row);para=null;continue;}
   if(!para){para=el('p');node.appendChild(para);}else para.appendChild(document.createElement('br'));
   inline(para,line);
  }
 }

 var host=null,root=null,wrap,launcher,panel,log,form,input,sendBtn,freshBtn,titleEl,subEl,closeBtn,tip=null,tipText=null,tipLive=false,tools=null,attachBtn=null,fileInput=null,dropEl=null,zoomEl=null,staged=[],stageSeq=0,warnTimer=0,dropDepth=0,bigs={},payloads={};
 var state={open:false,messages:[],pending:null,failed:null,lang:lang(),seq:0},stick=true,typingNode=null,waitTimer=0,typedAt=0;
 var TURN_RE=/^[A-Za-z0-9_-]{22,64}$/;
 function T(){return TEXT[state.lang]||TEXT.en;}
 function save(){store(CHAT_KEY,{v:2,m:state.messages,open:state.open,p:state.pending,f:state.failed&&{code:state.failed.code,retry:state.failed.retry},n:state.seq});}
 function narrow(){return window.matchMedia('(max-width:640px),(max-height:520px)').matches;}
 // 入口的位置:贴左边还是右边 + 上下方向上的比例(0 = 最上,1 = 最下)。记在这台设备上;默认右下角。
 var POS_KEY='mui_help_pos',pos={side:'right',ratio:1},probe=null,drag=null,dragged=false,snapTimer=0;
 function loadPos(){try{var raw=JSON.parse(localStorage.getItem(POS_KEY)||'null');if(raw&&(raw.s==='l'||raw.s==='r')&&typeof raw.r==='number'&&raw.r>=0&&raw.r<=1)pos={side:raw.s==='l'?'left':'right',ratio:raw.r};}catch(_){}}
 function savePos(){try{localStorage.setItem(POS_KEY,JSON.stringify({s:pos.side==='left'?'l':'r',r:Math.round(pos.ratio*1000)/1000}));}catch(_){}}
 function insets(){var px=function(v){v=parseFloat(v);return isFinite(v)?v:0;},cs=probe?getComputedStyle(probe):null;return cs?{t:px(cs.paddingTop),r:px(cs.paddingRight),b:px(cs.paddingBottom),l:px(cs.paddingLeft)}:{t:0,r:0,b:0,l:0};}
 // 边距:桌面 20、手机 16,左右一样;上下留同样的边距(加上刘海 / 底部横条的安全区)
 function bounds(){
  var n=narrow(),gap=n?16:20,size=n?52:56,s=insets(),vw=document.documentElement.clientWidth||window.innerWidth,vh=window.innerHeight,minTop=gap+s.t;
  return {gap:gap,size:size,vw:vw,vh:vh,minTop:minTop,maxTop:Math.max(minTop,vh-gap-size-s.b),leftX:gap+s.l,rightX:Math.max(gap+s.l,vw-gap-size-s.r)};
 }
 // 入口左上角在屏幕上的位置(由「贴哪边 + 上下比例」算出来)
 function spot(b){return {x:Math.round(pos.side==='left'?b.leftX:b.rightX),y:Math.round(b.minTop+pos.ratio*(b.maxTop-b.minTop))};}
 function setVar(name,value){if(host.style.getPropertyValue(name)!==value)host.style.setProperty(name,value);}
 // 对话窗开在哪(桌面、平板;手机上铺满,不走这里):入口在下半屏就往上开、在上半屏就往下开,
 // 那一边够放一个像样的窗口(至少 420 高)才这样开,横向和入口同一侧对齐(入口在左边就靠左、向右展开);
 // 不够高时开在入口旁边,竖直方向尽量对着入口、不出屏。和入口一样,贴哪条边就按哪条边量。
 function layoutPanel(b,c,low){
  if(narrow()){['--pl','--pr','--pt','--pb','--pw','--ph','--po','--pdx','--pdy'].forEach(function(k){host.style.removeProperty(k);});return;}
  var pad=16,gap=12,left=pos.side==='left',W=Math.round(Math.min(384,b.vw-2*pad)),full=Math.round(Math.max(240,Math.min(620,b.vh-2*pad))),need=Math.min(420,full);
  var room=low?c.y-gap-pad:b.vh-(c.y+b.size)-gap-pad,x,y,h,oy,dx=0,dy=0;
  if(room>=need){h=Math.round(Math.min(620,room));y=low?c.y-gap-h:c.y+b.size+gap;x=left?c.x:c.x+b.size-W;oy=low?'100%':'0%';dy=low?10:-10;}
  else{h=full;y=Math.round(Math.min(Math.max(c.y+b.size/2-h/2,pad),Math.max(pad,b.vh-pad-h)));x=left?c.x+b.size+gap:c.x-gap-W;oy=Math.round(Math.min(Math.max((c.y+b.size/2-y)/h,0),1)*100)+'%';dx=left?-10:10;}
  x=Math.round(Math.min(Math.max(x,pad),Math.max(pad,b.vw-pad-W)));
  setVar('--pl',left?x+'px':'auto');setVar('--pr',left?'auto':Math.max(0,b.vw-x-W)+'px');setVar('--pt',low?'auto':y+'px');setVar('--pb',low?Math.max(0,b.vh-y-h)+'px':'auto');
  setVar('--pw',W+'px');setVar('--ph',h+'px');setVar('--po',(left?'0%':'100%')+' '+oy);setVar('--pdx',dx+'px');setVar('--pdy',dy+'px');
 }
 function place(){
  if(!host)return;var b=bounds(),c=spot(b),left=pos.side==='left',low=c.y+b.size/2>=b.vh/2;
  setVar('--ll',left?c.x+'px':'auto');setVar('--lr',left?'auto':Math.max(0,b.vw-c.x-b.size)+'px');setVar('--lt',low?'auto':c.y+'px');setVar('--lb',low?Math.max(0,b.vh-c.y-b.size)+'px':'auto');
  if(!wrap.classList.contains('placed'))wrap.classList.add('placed');if(wrap.getAttribute('data-side')!==pos.side)wrap.setAttribute('data-side',pos.side);
  setVar('--tt',Math.round(c.y+b.size/2)+'px');setVar('--tl',left?Math.round(c.x+b.size+10)+'px':'auto');setVar('--tr',left?'auto':Math.round(b.vw-c.x+10)+'px');
  layoutPanel(b,c,low);
 }
 // 按住拖:动了一小段才算拖(不然就是普通的点一下);拖的时候跟着手走(不出屏),松手贴到所在那一半的边上
 function dragStart(e){
  if(e.pointerType==='mouse'&&e.button!==0)return;
  // 上一次拖动还没收尾:另一根手指按下来的不理;同一个指针又按了一次(上次的松手没收到),先把上次的收尾
  if(drag){if(drag.id!==e.pointerId)return;dragEnd({pointerId:drag.id,type:'pointercancel'});}
  var c=spot(bounds());
  drag={id:e.pointerId,sx:e.clientX,sy:e.clientY,ox:c.x,oy:c.y,cx:c.x,cy:c.y,x:e.clientX,moved:false,slop:e.pointerType==='mouse'?5:10};
  try{launcher.setPointerCapture(e.pointerId);}catch(_){}
 }
 function dragMove(e){
  if(!drag||e.pointerId!==drag.id)return;var dx=e.clientX-drag.sx,dy=e.clientY-drag.sy;
  // 鼠标键其实已经松开、只是松手那一下没送到页面(在窗口外松手等):就地收尾,不让入口一直粘在鼠标上
  if(e.pointerType==='mouse'&&e.buttons===0){dragEnd(e);return;}
  if(!drag.moved){if(Math.abs(dx)<drag.slop&&Math.abs(dy)<drag.slop)return;drag.moved=true;clearTimeout(snapTimer);wrap.classList.remove('snap');wrap.classList.add('dragging');}
  var b=bounds();drag.x=e.clientX;drag.cx=Math.min(Math.max(drag.ox+dx,0),Math.max(0,b.vw-b.size));drag.cy=Math.min(Math.max(drag.oy+dy,b.minTop),b.maxTop);
  setVar('--dx',Math.round(drag.cx-drag.ox)+'px');setVar('--dy',Math.round(drag.cy-drag.oy)+'px');
  if(e.cancelable)e.preventDefault();
 }
 function dragEnd(e){
  if(!drag||e.pointerId!==drag.id)return;var d=drag;drag=null;try{launcher.releasePointerCapture(e.pointerId);}catch(_){}
  if(!d.moved)return;
  var b=bounds();pos.side=(e.type==='pointerup'?e.clientX:d.x)<b.vw/2?'left':'right';pos.ratio=b.maxTop>b.minTop?Math.min(1,Math.max(0,(d.cy-b.minTop)/(b.maxTop-b.minTop))):1;savePos();
  // 先按新位置贴好边,同时用位移把它留在松手的地方(这时还没有过渡),再放开位移 → 滑到边上
  place();var c=spot(b);setVar('--dx',Math.round(d.cx-c.x)+'px');setVar('--dy',Math.round(d.cy-c.y)+'px');void launcher.offsetWidth;
  wrap.classList.remove('dragging');wrap.classList.add('snap');clearTimeout(snapTimer);snapTimer=setTimeout(function(){wrap.classList.remove('snap');},320);
  if(host.parentNode!==document.body)pinned=host.parentNode;adopt();
  // 拖完松手那一下不算点击
  dragged=true;setTimeout(function(){dragged=false;},400);
 }
 function scrollDown(force){if(force||stick)log.scrollTop=log.scrollHeight;}
 function bubble(role,text,files,id){var n=el('div','msg '+(role==='user'?'me':'bot'));if(role!=='user'){rich(n,text);return n;}
  if(files&&files.length){var box=el('div','atts');files.forEach(function(f,i){if(f.k==='i'){var b=el('button','pv');b.type='button';b.title=f.n||'';b.setAttribute('aria-label',T().view+' '+(f.n||''));if(THUMB_RE.test(f.t||'')){var im=document.createElement('img');im.src=f.t;im.alt='';b.appendChild(im);}
    b.addEventListener('click',function(){openZoom(f.t,bigs[id+':'+i]);});box.appendChild(b);}else box.appendChild(fileChip('file',f));});n.appendChild(box);if(!text)n.classList.add('bare');}
  if(text)n.appendChild(el('span','',text));return n;}
 function renderLog(){
  log.textContent='';var t=T(),hello=bubble('assistant',t.hello);log.appendChild(hello);
  if(!state.messages.length&&!state.pending){var chips=el('div','chips');
   if(TRIAL_BOT){var tc=el('button','chip trial');tc.type='button';tc.innerHTML=ICONS.ticket;tc.appendChild(el('span','',t.trialChip));tc.addEventListener('click',askTrial);chips.appendChild(tc);}
   t.chips.forEach(function(q){var b=el('button','chip',q);b.type='button';b.addEventListener('click',function(){ask(q);});chips.appendChild(b);});log.appendChild(chips);}
  state.messages.forEach(function(m){if(m.role==='note'){log.appendChild(el('div','msg notice',m.content));return;}log.appendChild(bubble(m.role,m.content,m.files,m.id));});
  // 回答在写的时候:最下面一个「正在输入」(写完整条一起出现,不逐字往外蹦)
  if(state.pending){typingNode=el('div','msg bot typing');var d=el('span','dots');d.innerHTML='<i></i><i></i><i></i>';typingNode.appendChild(d);log.appendChild(typingNode);}else typingNode=null;
  if(state.failed&&!state.pending){var box=el('div','msg notice err');inline(box,state.failed.text);if(state.failed.retry){var r=el('button','retry',t.retry);r.type='button';r.addEventListener('click',function(){retry();});box.appendChild(r);}log.appendChild(box);}
  scrollDown(true);
 }
 function renderStatic(){
  var t=T();launcher.setAttribute('aria-label',state.open?t.close:t.open);launcher.title=state.open?t.close:t.open+' · '+t.move;launcher.setAttribute('aria-expanded',String(state.open));
  panel.setAttribute('aria-label',t.title);titleEl.textContent=t.title;subEl.textContent='';subEl.appendChild(document.createTextNode(t.sub[0]));var mail=el('a','',t.sub[1]);mail.href=GROUP;mail.target='_blank';mail.rel='noopener noreferrer';mail.title=GROUP.replace('https://','');subEl.appendChild(mail);if(t.sub[2])subEl.appendChild(document.createTextNode(t.sub[2]));input.placeholder=t.ph;
  closeBtn.setAttribute('aria-label',t.close);closeBtn.title=t.close;freshBtn.setAttribute('aria-label',t.fresh);freshBtn.title=t.fresh;freshBtn.disabled=!!state.pending||(!state.messages.length&&!state.failed);
  if(tipText)tipText.textContent=t.tip;syncTip();
  if(attachBtn){attachBtn.lastChild.textContent=t.attach;attachBtn.title=t.attachTip;attachBtn.setAttribute('aria-label',t.attachTip);dropEl.querySelector('strong').textContent=t.drop;dropEl.querySelector('small').textContent=t.dropSub;renderFiles();}
  syncSend();
 }
 function syncSend(){var t=T();wrap.classList.toggle('busy',!!state.pending);sendBtn.disabled=!input.value.trim()&&!staged.length;sendBtn.setAttribute('aria-label',t.send);sendBtn.title=t.send;}
 function grow(){input.style.height='auto';input.style.height=Math.min(120,input.scrollHeight)+'px';}
 // 附件:图片(png / jpg / webp / gif,最大 10 MB)、日志文本(最大 2 MB),一次最多 4 个;先放在输入框上方,发的时候和文字一起走
 var MAX_FILES=4,ACCEPT='image/png,image/jpeg,image/webp,image/gif,.txt,.log,.json,.yaml,.yml,.conf,.csv',THUMB_RE=/^data:image\/jpeg;base64,[A-Za-z0-9+\/=]+$/;
 function kindOf(f){var n=String(f.name||'').toLowerCase(),ty=String(f.type||'').toLowerCase();if(/^image\/(png|jpeg|webp|gif)$/.test(ty))return 'i';if(/\.(txt|log|json|ya?ml|conf|csv)$/.test(n)||/^text\//.test(ty))return 't';return '';}
 function sizeText(z){return z<1024?z+' B':z<1048576?Math.max(1,Math.round(z/1024))+' KB':(z/1048576).toFixed(z<10485760?1:0)+' MB';}
 // 长文件名中间省略、保留扩展名:godusevpn-diag-20261128-030201.zip → godusevpn…0201.zip(卡片里放得下、看得到 .zip)
 function shortName(n){n=String(n||'');if(n.length<=20)return n;var m=/\.[A-Za-z0-9]{1,6}$/.exec(n),ext=m?m[0]:'',base=n.slice(0,n.length-ext.length);return base.slice(0,Math.max(4,13-ext.length))+'\u2026'+base.slice(-4)+ext;}
 // 图片转成 data:(页面的安全策略只放行 data: 图片,不放行 blob:):缩略图 160px,放大看用 1600px;透明底垫白
 function imgData(file,max,q,done){var draw=function(src,w,h){try{var k=Math.min(1,max/Math.max(w,h)),c=document.createElement('canvas'),g;c.width=Math.max(1,Math.round(w*k));c.height=Math.max(1,Math.round(h*k));g=c.getContext('2d');g.fillStyle='#fff';g.fillRect(0,0,c.width,c.height);g.drawImage(src,0,0,c.width,c.height);done(c.toDataURL('image/jpeg',q));}catch(_){done('');}};
  if(window.createImageBitmap){createImageBitmap(file).then(function(b){draw(b,b.width,b.height);if(b.close)b.close();},function(){done('');});return;}
  try{var r=new FileReader();r.onload=function(){var im=new Image();im.onload=function(){draw(im,im.naturalWidth,im.naturalHeight);};im.onerror=function(){done('');};im.src=r.result;};r.onerror=function(){done('');};r.readAsDataURL(file);}catch(_){done('');}}
 function warn(text){if(!tools)return;var w=tools.querySelector('.warn');if(!w){w=el('span','warn');w.setAttribute('role','status');tools.appendChild(w);}w.textContent=text;clearTimeout(warnTimer);warnTimer=setTimeout(function(){if(w.parentNode)w.parentNode.removeChild(w);},4500);}
 function addFiles(list){var t=T(),bad='';[].slice.call(list||[]).forEach(function(f){if(bad)return;if(staged.length>=MAX_FILES){bad=t.tooMany;return;}var k=kindOf(f);if(!k){bad=t.badType;return;}if(f.size>(k==='i'?10485760:k==='z'?5242880:2097152)){bad=t.tooBig.replace('{name}',shortName(f.name));return;}
   var item={id:++stageSeq,k:k,n:String(f.name||t.imageWord).slice(0,120),z:f.size,f:f,t:''};staged.push(item);if(k==='i')imgData(f,160,.72,function(d){item.t=THUMB_RE.test(d)?d:'';renderFiles();});});
  renderFiles();if(bad)warn(bad);}
 function fileChip(cls,f){var c=el('span',cls);c.innerHTML=f.k==='z'?ICONS.zip:ICONS.doc;c.appendChild(el('span','nm',shortName(f.n)));c.title=f.n+(f.z?' \u00b7 '+sizeText(f.z):'');return c;}
 function renderFiles(){if(!tools)return;var t=T(),anchor=tools.querySelector('.warn');[].slice.call(tools.querySelectorAll('.att')).forEach(function(n){tools.removeChild(n);});
  staged.forEach(function(s){var c;if(s.k==='i'){c=el('div','att pic');var v=el('button','view');v.type='button';v.title=s.n+' \u00b7 '+sizeText(s.z);v.setAttribute('aria-label',t.view+' '+s.n);if(s.t){var im=document.createElement('img');im.src=s.t;im.alt='';v.appendChild(im);}else v.innerHTML=ICONS.image;
    v.addEventListener('click',function(){openZoom(s.t,s.f);});c.appendChild(v);}else c=fileChip('att',s);
   var rm=el('button','rm');rm.type='button';rm.innerHTML=ICONS.down;rm.title=t.remove;rm.setAttribute('aria-label',t.remove+' '+s.n);
   rm.addEventListener('click',function(){staged=staged.filter(function(x){return x.id!==s.id;});renderFiles();if(!narrow())input.focus({preventScroll:true});});c.appendChild(rm);tools.insertBefore(c,anchor);});
  tools.classList.toggle('has-files',!!staged.length);syncSend();}
 function hasFiles(event){var dt=event.dataTransfer;return !!dt&&[].indexOf.call(dt.types||[],'Files')>=0;}
 // 点小图全屏看大图:先显示缩略图,本页还留着原图就换成 1600px 的;点空白处、× 或 Esc 关
 function openZoom(thumb,file){closeZoom();var t=T();zoomEl=el('div','zoom');zoomEl.setAttribute('role','dialog');zoomEl.setAttribute('aria-modal','true');zoomEl.setAttribute('aria-label',t.view);
  var im=document.createElement('img');im.alt='';if(THUMB_RE.test(thumb||''))im.src=thumb;zoomEl.appendChild(im);var x=el('button','x');x.type='button';x.innerHTML=ICONS.down;x.title=t.closeView;x.setAttribute('aria-label',t.closeView);zoomEl.appendChild(x);
  zoomEl.addEventListener('click',function(event){if(event.target!==im)closeZoom();});wrap.appendChild(zoomEl);x.focus({preventScroll:true});
  if(file){var mine=zoomEl;imgData(file,1600,.88,function(d){if(zoomEl===mine&&THUMB_RE.test(d))im.src=d;});}}
 function closeZoom(){if(zoomEl&&zoomEl.parentNode)zoomEl.parentNode.removeChild(zoomEl);zoomEl=null;}
 // 发的时候把附件整理成交给接口的样子(见文件头)。整理失败的那一个改成一句说明,不让整条消息发不出去
 function readText(file){return file.text?file.text():new Promise(function(ok,no){var r=new FileReader();r.onload=function(){ok(String(r.result||''));};r.onerror=no;r.readAsText(file);});}
 function clipText(t,max,head){t=String(t||'').replace(/\r\n?/g,'\n');if(t.length<=max)return t;if(head)return t.slice(0,max-20)+'\n…(后面省略)';var keep=max-60,front=Math.round(keep*.12);return t.slice(0,front)+'\n…(中间省略 '+(t.length-keep)+' 字)…\n'+t.slice(t.length-(keep-front));}
 // 诊断包:读中央目录,只解 .log / .json / .txt / .yaml / .conf(存储或 deflate);浏览器没有 DecompressionStream 就解不了
 function unzipText(file){if(typeof DecompressionStream!=='function'||!file.arrayBuffer)return Promise.resolve(null);
  return file.arrayBuffer().then(function(ab){var buf=new Uint8Array(ab),dv=new DataView(ab),end=-1,i;for(i=buf.length-22;i>=Math.max(0,buf.length-65558);i--)if(dv.getUint32(i,true)===0x06054b50){end=i;break;}if(end<0)return null;
   var count=dv.getUint16(end+10,true),p=dv.getUint32(end+16,true),jobs=[],dec=new TextDecoder();
   for(var n=0;n<count&&p+46<=buf.length&&dv.getUint32(p,true)===0x02014b50;n++){var method=dv.getUint16(p+10,true),csize=dv.getUint32(p+20,true),usize=dv.getUint32(p+24,true),nl=dv.getUint16(p+28,true),xl=dv.getUint16(p+30,true),cl=dv.getUint16(p+32,true),lho=dv.getUint32(p+42,true),name=dec.decode(buf.subarray(p+46,p+46+nl));p+=46+nl+xl+cl;
    if(!/\.(log|json|txt|ya?ml|conf)$/i.test(name)||usize>8388608||lho+30>buf.length)continue;
    (function(name,method,start,csize){var data=buf.subarray(start,start+csize);jobs.push((method===0?Promise.resolve(data):method===8?new Response(new Blob([data]).stream().pipeThrough(new DecompressionStream('deflate-raw'))).arrayBuffer().then(function(b){return new Uint8Array(b);}):Promise.resolve(null)).then(function(bytes){return bytes?{name:name,text:dec.decode(bytes)}:null;},function(){return null;}));})(name,method,lho+30+dv.getUint16(lho+26,true)+dv.getUint16(lho+28,true),csize);}
   return Promise.all(jobs).then(function(list){return list.filter(Boolean);});});}
 function prepFile(x){var words=MASK[state.lang]||MASK.en,note=function(text){return {k:'t',n:x.n,x:text};};
  var job=x.k==='i'?new Promise(function(done){imgData(x.f,1600,.85,function(d){if(d&&d.length<=2600000)return done(d);imgData(x.f,1280,.72,done);});}).then(function(d){return THUMB_RE.test(d||'')&&d.length<=2600000?{k:'i',n:x.n,d:d}:note('(这张图片读不出来)');})
   :x.k==='t'?readText(x.f).then(function(t){return note(clipText(redact(t,words),46000,/\.json$/i.test(x.n)));})
   :unzipText(x.f).then(function(list){if(!list||!list.length)return note('(这个诊断包在这个浏览器里解不开,请改发里面的 service.log)');var out='',left=46000;
     list.forEach(function(e){if(left<300)return;var part=clipText(redact(e.text,words),Math.min(12000,left-40),/\.json$/i.test(e.name));out+=(out?'\n\n':'')+'=== '+e.name+' ===\n'+part;left-=part.length+40;});return note(out);});
  return job.then(null,function(){return note('(这个附件读取失败)');});}
 // 这一轮要交给接口的附件:按消息顺序最多 4 个
 function filesFor(ids){return Promise.all(ids.map(function(id){return payloads[id]||Promise.resolve([]);})).then(function(groups){var out=[];groups.forEach(function(g){(g||[]).forEach(function(f){if(out.length<MAX_FILES)out.push(f);});});return out;},function(){return [];});}
 function viewport(){
  if(!state.open||!narrow()){host.style.removeProperty('--vh');host.style.removeProperty('--top');return;}
  var vv=window.visualViewport;if(vv){host.style.setProperty('--vh',Math.round(vv.height)+'px');host.style.setProperty('--top',Math.round(vv.offsetTop)+'px');}
 }
 var lockedScroll=null;
 function lockPage(on){
  var docEl=document.documentElement;
  if(on&&narrow()&&lockedScroll===null){lockedScroll=docEl.style.overflow;docEl.style.overflow='hidden';}
  else if(!on&&lockedScroll!==null){docEl.style.overflow=lockedScroll;lockedScroll=null;}
 }
 function setOpen(next,focus){
  if(state.open===next)return;state.open=next;save();if(!next)closeZoom();if(next){store(TIP_SEEN,1);tipLive=false;}
  if(next){place();panel.hidden=false;state.lang=lang();renderStatic();renderLog();lockPage(true);viewport();void panel.offsetWidth;wrap.classList.add('open');if(focus!==false&&!narrow())setTimeout(function(){input.focus({preventScroll:true});},60);}
  else{wrap.classList.remove('open');lockPage(false);viewport();setTimeout(function(){if(!state.open)panel.hidden=true;},190);renderStatic();if(focus!==false)launcher.focus({preventScroll:true});}
 }
 function fail(code,retryable){var t=T();state.failed={code:code,text:(t.e[code]||t.e.DEFAULT),retry:retryable};}
 // 给接口的历史按「逻辑顺序」:每条回答跟在它回答的那几句后面;回答期间又发来的排在回答之后,下一轮再回
 function logical(){
  var ids={},after={},out=[];state.messages.forEach(function(m){ids[m.id]=1;});
  state.messages.forEach(function(m){if(m.role==='assistant'&&m.to!=null&&ids[m.to])(after[m.to]=after[m.to]||[]).push(m);});
  state.messages.forEach(function(m){if(m.role==='assistant'&&m.to!=null&&ids[m.to])return;out.push(m);if(after[m.id])out.push.apply(out,after[m.id]);});
  return out;
 }
 function history(batch){
  var last=batch[batch.length-1],out=[],list=logical();
  for(var i=0;i<list.length;i++){var m=list[i];if(m.role==='user'&&!m.a&&batch.indexOf(m.id)<0)continue;if(m.role==='user'||m.role==='assistant')out.push({role:m.role,content:m.role==='assistant'?m.content.slice(0,2500):m.content+(m.files&&m.files.length?(m.content?'\n':'')+m.files.map(function(f){return '['+(f.k==='i'?T().imageWord:T().fileWord)+' '+shortName(f.n)+']';}).join(' '):'')});if(m.role==='user'&&m.id===last)break;}
  return out.slice(-12);
 }
 function unanswered(){var p=state.pending;return state.messages.filter(function(m){return m.role==='user'&&!m.a&&!(p&&p.ids.indexOf(m.id)>=0);});}
 function turnId(){var a=new Uint8Array(18),s='';crypto.getRandomValues(a);for(var i=0;i<a.length;i++)s+=String.fromCharCode(a[i]);return btoa(s).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');}
 function nap(ms){return new Promise(function(resolve){var done=function(){clearTimeout(timer);window.removeEventListener('online',done);document.removeEventListener('visibilitychange',seen);resolve();},seen=function(){if(document.visibilityState==='visible')done();},timer=setTimeout(done,ms);window.addEventListener('online',done);document.addEventListener('visibilitychange',seen);});}
 // 等对方说完再回:最后一条发出后停一会儿(像一句完整的话就短一点),还在打字就再等;从第一条没回的算起最多等 20 秒
 function schedule(){
  clearTimeout(waitTimer);waitTimer=0;if(state.pending)return;var list=unanswered();if(!list.length)return;
  var now=Date.now(),last=list[list.length-1],quiet=/[?？。.!！]\s*$/.test(last.content)||last.content.length>=24?1200:2600;
  var since=now-(last.at||0),waited=now-(list[0].at||0),typing=!!(input&&input.value.trim())&&now-typedAt<3500;
  if(waited<20000&&(typing||since<quiet)){waitTimer=setTimeout(schedule,typing?700:Math.max(150,quiet-since));return;}
  send(list.map(function(m){return m.id;}));
 }
 function send(ids,again){
  var turn=turnId();state.pending={turn:turn,ids:ids,again:!!again};state.failed=null;stick=true;save();renderStatic();renderLog();
  talk(turn,history(ids),ids);
 }
 async function talk(turn,messages,ids){
  var text='',ended=false;
  try{
   // 这一轮的附件整理好了再发(一般早就好了:发之前要等对方说完);等的时候这一轮被取消了就不发
   var files=ids?await filesFor(ids):[],p0=state.pending;if(!p0||p0.turn!==turn)return;
   var res=await fetch(API+'chat',{method:'POST',headers:{'Content-Type':'application/json',Accept:'text/event-stream'},credentials:'omit',cache:'no-store',referrerPolicy:'no-referrer',body:JSON.stringify(files.length?{messages:messages,lang:state.lang,turn:turn,files:files}:{messages:messages,lang:state.lang,turn:turn})});
   if(!res.ok){var code='DEFAULT';try{var data=await res.json();code=data&&data.error&&data.error.code||code;}catch(_){}return stop(turn,code,!/^SUPPORT_(?:DAILY_LIMIT|DISABLED|MESSAGE_TOO_LONG)$/.test(code));}
   if((res.headers.get('content-type')||'').indexOf('event-stream')<0){var j=null;try{j=await res.json();}catch(_){}return j&&j.resume?poll(turn):stop(turn,'DEFAULT',true);}
   var take=function(block){var lines=block.split(/\r?\n/),payload='';for(var i=0;i<lines.length;i++)if(lines[i].slice(0,5)==='data:')payload+=lines[i].slice(5).replace(/^ /,'');if(!payload)return;var ev;try{ev=JSON.parse(payload);}catch(_){return;}if(typeof ev.t==='string')text+=ev.t;else if(ev.done)ended=true;};
   if(res.body&&res.body.getReader&&window.TextDecoder){
    var reader=res.body.getReader(),decoder=new TextDecoder(),buffer='';
    for(;;){var chunk=await reader.read();if(chunk.value)buffer+=decoder.decode(chunk.value,{stream:true});var cut;while((cut=buffer.search(/\r?\n\r?\n/))>=0){take(buffer.slice(0,cut));buffer=buffer.slice(cut).replace(/^\r?\n\r?\n/,'');}if(chunk.done){if(buffer.trim())take(buffer);break;}}
   }else (await res.text()).split(/\r?\n\r?\n/).forEach(take);
  }catch(_){}
  if(ended&&text.trim())return finish(turn,text.trim());
  poll(turn); // 断在半路、刷新、上游出错:以后端存的为准(后端一直在接着写)
 }
 // 凭回合号去后端取这一回合的回答。断网时等网络回来再取;后端说没了 / 失败了就重问一次
 async function poll(turn){
  var delay=800,failingSince=0;
  for(;;){
   if(!state.pending||state.pending.turn!==turn)return;
   var r=null,status=0;
   try{var res=await fetch(API+'reply',{method:'POST',headers:{'Content-Type':'application/json',Accept:'application/json'},credentials:'omit',cache:'no-store',referrerPolicy:'no-referrer',body:JSON.stringify({turn:turn})});status=res.status;try{r=await res.json();}catch(_){}}catch(_){}
   if(r&&r.ok){
    failingSince=0;delay=1200;
    if(r.state==='done')return finish(turn,String(r.text||'').trim());
    if(r.state==='failed')return String(r.text||'').trim()?finish(turn,String(r.text).trim()):reask(turn);
   }else if(status===404)return reask(turn);
   else if(status===400||status===403)return stop(turn,'DEFAULT',true);
   else{if(navigator.onLine!==false){failingSince=failingSince||Date.now();if(Date.now()-failingSince>600000)return stop(turn,'NETWORK',true);}delay=Math.min(delay*1.6,10000);}
   await nap(delay);
  }
 }
 function reask(turn){var p=state.pending;if(!p||p.turn!==turn)return;if(p.again)return stop(turn,'DEFAULT',true);var ids=p.ids.filter(function(id){return state.messages.some(function(m){return m.id===id&&m.role==='user'&&!m.a;});});state.pending=null;if(!ids.length){save();renderStatic();renderLog();return schedule();}send(ids,true);}
 function finish(turn,text){
  var p=state.pending;if(!p||p.turn!==turn)return;if(!text)return reask(turn);
  state.pending=null;state.failed=null;
  state.messages.forEach(function(m){if(m.role==='user'&&p.ids.indexOf(m.id)>=0){m.a=1;delete payloads[m.id];}});
  state.messages.push({role:'assistant',content:text,id:++state.seq,to:p.ids[p.ids.length-1]});
  if(state.messages.length>KEEP)state.messages=state.messages.slice(-KEEP);
  save();renderStatic();renderLog();schedule();
 }
 function stop(turn,code,retryable){var p=state.pending;if(!p||p.turn!==turn)return;state.pending=null;fail(code,retryable);save();renderStatic();renderLog();}
 // 发一条:先显示出来,等对方说完再一起交给后端;回答进行中也能接着发
 function ask(raw){
  var words=MASK[state.lang]||MASK.en,typed=String(raw).replace(/\u0000/g,'').trim();if(!typed&&!staged.length)return;
  // 附件在交给接口的文字里占「[图片 短名]」这样的位置,算进 1500 字上限
  var extra=staged.reduce(function(n,x){return n+shortName(x.n).length+8;},0);if(staged.length&&typed.length+extra>MAX_INPUT){fail('SUPPORT_MESSAGE_TOO_LONG',false);renderLog();return;}
  if(typed.length>MAX_INPUT){fail('SUPPORT_MESSAGE_TOO_LONG',false);renderLog();return;}
  var safe=redact(typed,words),files=staged.map(function(x){return {k:x.k,n:x.n,z:x.z,t:x.t||''};}),mid=++state.seq;
  staged.forEach(function(x,i){if(x.k==='i')bigs[mid+':'+i]=x.f;});if(staged.length)payloads[mid]=Promise.all(staged.map(prepFile));
  state.messages.push(files.length?{role:'user',content:safe,id:mid,at:Date.now(),files:files}:{role:'user',content:safe,id:mid,at:Date.now()});
  if(files.length){staged=[];renderFiles();}
  if(safe!==typed)state.messages.push({role:'note',content:T().hidden,id:++state.seq});
  if(!state.pending)state.failed=null;
  input.value='';grow();save();renderStatic();renderLog();schedule();
 }
 function retry(){if(state.pending)return;state.failed=null;var list=unanswered();if(!list.length){save();renderLog();return;}send(list.map(function(m){return m.id;}));}
 // 「领取免费试用节点」:不经过 AI,直接按后台的设置回答(用户 11-28 定的话术);这一问一答留在对话里,之后接着问时客服看得到
 function askTrial(){
  if(!TRIAL_BOT)return;var t=T(),q={role:'user',content:t.trialChip,id:++state.seq,at:Date.now(),a:1};
  state.messages.push(q);state.messages.push({role:'assistant',content:(TRIAL_AT?t.trialA:t.trialA0).replace('{url}','https://t.me/'+TRIAL_BOT+'?start=trial').replace('{time}',TRIAL_AT),id:++state.seq,to:q.id});
  if(state.messages.length>KEEP)state.messages=state.messages.slice(-KEEP);
  if(!state.pending)state.failed=null;stick=true;store(TIP_SEEN,1);save();renderStatic();renderLog();
 }
 // 页面开着模态框(下单、付款、重置)时提示先收起:电脑上入口会挪进框那一层,提示往里侧伸会浮在框外的遮罩上、压到框边
 function modalOpen(){var list=document.querySelectorAll('dialog[open]');for(var i=0;i<list.length;i++){var modal=true;try{modal=list[i].matches(':modal');}catch(_){}if(modal)return true;}return false;}
 function startTip(){if(!tip||!TRIAL_BOT||state.open||store(TIP_SEEN)||modalOpen())return;if(document.visibilityState==='hidden'){armTip();return;}store(TIP_SEEN,1);tipLive=true;syncTip();setTimeout(function(){tipLive=false;syncTip();},TIP_MS);}
 function armTip(){if(document.visibilityState!=='hidden'){setTimeout(startTip,TIP_DELAY);return;}document.addEventListener('visibilitychange',function seen(){if(document.visibilityState==='hidden')return;document.removeEventListener('visibilitychange',seen);setTimeout(startTip,TIP_DELAY);});}
 function syncTip(){if(!tip)return;var on=tipLive&&!state.open&&!modalOpen();tip.classList.toggle('on',on);tip.setAttribute('aria-hidden',on?'false':'true');}
 function fresh(){if(state.pending)return;clearTimeout(waitTimer);waitTimer=0;state.messages=[];state.failed=null;save();renderStatic();renderLog();if(!narrow())input.focus({preventScroll:true});}

 // 页面开着原生的模态框(订单、付款)时,入口挪进那个框里:不然它被挡在后面点不到。
 // 只有入口那一小块不压在框上时才挪(桌面上框在中间、入口在角上);手机上框几乎占满屏,入口挪进去会盖住框里的按钮,
 // 那就留在框后面(框关掉就能点)。例外:入口已经在框里、用户自己把它拖到了压着框的地方——那是他放的,
 // 留在框里(还能再拖走),到这个框关掉为止;不然一松手它就掉到框后面、抓不回来。
 var pinned=null;
 function owner(){
  var list=document.querySelectorAll('dialog[open]');
  for(var i=list.length-1;i>=0;i--){
   var modal=true;try{modal=list[i].matches(':modal');}catch(_){}
   if(!modal)continue;
   if(list[i]===pinned)return pinned;
   pinned=null;
   var r=list[i].getBoundingClientRect(),b=bounds(),c=spot(b);
   return c.x<r.right+8&&c.x+b.size>r.left-8&&c.y<r.bottom+8&&c.y+b.size>r.top-8?document.body:list[i];
  }
  pinned=null;return document.body;
 }
 function adopt(){if(!host)return;var next=owner();if(host.parentNode===next)return;var top=log?log.scrollTop:0;next.appendChild(host);if(log)log.scrollTop=top;}

 function build(){
  host=document.createElement('div');host.id='mui-support';host.setAttribute('data-no-i18n','');
  root=host.attachShadow({mode:'open'});
  // 样式:优先用可构造样式表(不受「禁止内联样式」的页面策略影响),旧浏览器退回 <style>
  var sheet=null;try{if('adoptedStyleSheets' in root&&typeof CSSStyleSheet==='function'&&CSSStyleSheet.prototype.replaceSync){sheet=new CSSStyleSheet();sheet.replaceSync(CSS);root.adoptedStyleSheets=[sheet];}}catch(_){sheet=null;}
  if(!sheet){var style=document.createElement('style');style.textContent=CSS;root.appendChild(style);}
  wrap=el('div','wrap');probe=el('div','probe');wrap.appendChild(probe);loadPos();
  launcher=el('button','launcher');launcher.type='button';launcher.innerHTML=ICONS.chat+ICONS.close;launcher.setAttribute('aria-controls','gvs-panel');
  panel=el('section','panel');panel.id='gvs-panel';panel.setAttribute('role','dialog');panel.hidden=true;
  var head=el('header','head'),avatar=el('span','avatar'),img=document.createElement('img');img.src='logo.svg';img.alt='';img.width=24;img.height=24;avatar.appendChild(img);
  var who=el('div','who');titleEl=el('strong');subEl=el('small');who.appendChild(titleEl);who.appendChild(subEl);
  freshBtn=el('button','icon');freshBtn.type='button';freshBtn.innerHTML=ICONS.fresh;closeBtn=el('button','icon');closeBtn.type='button';closeBtn.innerHTML=ICONS.down;
  head.appendChild(avatar);head.appendChild(who);head.appendChild(freshBtn);head.appendChild(closeBtn);
  log=el('div','log');log.setAttribute('role','log');log.setAttribute('aria-live','polite');log.tabIndex=0;
  form=el('form','composer');form.noValidate=true;input=document.createElement('textarea');input.rows=1;input.maxLength=MAX_INPUT;input.autocomplete='off';input.setAttribute('enterkeyhint','send');
  sendBtn=el('button','send');sendBtn.type='submit';sendBtn.innerHTML=ICONS.send;form.appendChild(input);form.appendChild(sendBtn);
  tools=el('div','tools');attachBtn=el('button','attach');attachBtn.type='button';attachBtn.innerHTML=ICONS.clip;attachBtn.appendChild(el('span'));tools.appendChild(attachBtn);
  fileInput=document.createElement('input');fileInput.type='file';fileInput.multiple=true;fileInput.accept=ACCEPT;fileInput.hidden=true;fileInput.tabIndex=-1;
  dropEl=el('div','drop');dropEl.innerHTML=ICONS.upload;dropEl.appendChild(el('strong'));dropEl.appendChild(el('small'));dropEl.setAttribute('aria-hidden','true');
  panel.appendChild(head);panel.appendChild(log);panel.appendChild(tools);panel.appendChild(form);panel.appendChild(fileInput);panel.appendChild(dropEl);wrap.appendChild(panel);
  tip=el('div','tip');tip.setAttribute('role','note');tip.setAttribute('aria-hidden','true');tip.innerHTML='<i>'+ICONS.ticket+'</i>';tipText=el('span');tip.appendChild(tipText);wrap.appendChild(tip);
  wrap.appendChild(launcher);root.appendChild(wrap);
  launcher.addEventListener('click',function(event){if(dragged){dragged=false;event.preventDefault();return;}setOpen(!state.open);});closeBtn.addEventListener('click',function(){setOpen(false);});freshBtn.addEventListener('click',fresh);
  launcher.addEventListener('pointerdown',dragStart);launcher.addEventListener('pointermove',dragMove);launcher.addEventListener('pointerup',dragEnd);launcher.addEventListener('pointercancel',dragEnd);launcher.addEventListener('lostpointercapture',dragEnd);
  launcher.addEventListener('dragstart',function(event){event.preventDefault();});launcher.addEventListener('contextmenu',function(event){if(drag&&drag.moved)event.preventDefault();});
  form.addEventListener('submit',function(event){event.preventDefault();ask(input.value);});
  input.addEventListener('input',function(){typedAt=Date.now();grow();syncSend();if(waitTimer)schedule();});
  input.addEventListener('keydown',function(event){if(event.key!=='Enter'||event.shiftKey||event.isComposing||event.keyCode===229)return;if(window.matchMedia('(pointer:coarse)').matches)return;event.preventDefault();ask(input.value);});
  log.addEventListener('scroll',function(){stick=log.scrollHeight-log.scrollTop-log.clientHeight<48;},{passive:true});
  // 附件:点回形针选文件;截图能直接粘贴;电脑上能把文件拖进对话窗(拖进来时整窗出提示,松开就加上)
  attachBtn.addEventListener('click',function(){if(staged.length>=MAX_FILES){warn(T().tooMany);return;}fileInput.value='';fileInput.click();});
  fileInput.addEventListener('change',function(){addFiles(fileInput.files);fileInput.value='';});
  input.addEventListener('paste',function(event){var cd=event.clipboardData,list=[];if(!cd)return;if(cd.files&&cd.files.length)list=[].slice.call(cd.files);else if(cd.items)[].forEach.call(cd.items,function(it){if(it.kind==='file'){var f=it.getAsFile();if(f)list.push(f);}});if(!list.length)return;if(!cd.getData('text'))event.preventDefault();addFiles(list);});
  panel.addEventListener('dragenter',function(event){if(!hasFiles(event))return;event.preventDefault();dropDepth++;panel.classList.add('dropping');});
  panel.addEventListener('dragover',function(event){if(!hasFiles(event))return;event.preventDefault();event.dataTransfer.dropEffect='copy';});
  panel.addEventListener('dragleave',function(event){if(!hasFiles(event))return;dropDepth=Math.max(0,dropDepth-1);if(!dropDepth)panel.classList.remove('dropping');});
  panel.addEventListener('drop',function(event){if(!hasFiles(event))return;event.preventDefault();dropDepth=0;panel.classList.remove('dropping');addFiles(event.dataTransfer.files);});
  // 对话窗开着时文件松在页面别处:接住、什么都不做(不然浏览器会直接打开那个文件,页面就没了)
  ['dragover','drop'].forEach(function(type){document.addEventListener(type,function(event){if(state.open&&hasFiles(event))event.preventDefault();});});
  // 这里的按键、点击不外传:页面自己的快捷键、「点框外关闭」不该被对话窗里的操作触发
  ['keydown','keyup','keypress','click','mousedown','pointerdown','touchstart'].forEach(function(type){host.addEventListener(type,function(event){if(type==='keydown'&&event.key==='Escape'&&(zoomEl||state.open)){event.preventDefault();if(zoomEl)closeZoom();else setOpen(false);}event.stopPropagation();},type==='touchstart'?{passive:true}:false);});
  var sysLight=window.matchMedia?window.matchMedia('(prefers-color-scheme: light)'):null;var theme=function(){var set=document.documentElement.getAttribute('data-theme'),want=set==='light'||set==='dark'?set:(sysLight&&sysLight.matches?'light':'dark');if(host.getAttribute('data-theme')!==want)host.setAttribute('data-theme',want);};theme();if(sysLight){if(sysLight.addEventListener)sysLight.addEventListener('change',theme);else if(sysLight.addListener)sysLight.addListener(theme);}
  document.addEventListener('gv:theme-change',theme);
  new MutationObserver(function(){theme();adopt();syncTip();var now=lang();if(now!==state.lang){state.lang=now;renderStatic();if(state.open)renderLog();}}).observe(document.documentElement,{attributes:true,subtree:true,attributeFilter:['open','data-theme','lang']});
  document.addEventListener('close',adopt,true);document.addEventListener('cancel',function(){setTimeout(adopt,0);},true);
  document.addEventListener('change',function(event){var id=event.target&&event.target.id;if(id==='gp-language'||id==='store-language'||id==='lab-language'||id==='f-lang')setTimeout(function(){var now=lang();if(now!==state.lang){state.lang=now;renderStatic();if(state.open)renderLog();}},0);},true);
  if(window.visualViewport){window.visualViewport.addEventListener('resize',viewport);window.visualViewport.addEventListener('scroll',viewport);}
  // 在别的标签页里把入口挪了位置:这一页也跟过去(位置记在这台设备上,几个标签页共用)
  window.addEventListener('storage',function(event){if(event.key!==POS_KEY||drag)return;var before=pos.side+':'+pos.ratio;pos={side:'right',ratio:1};loadPos();if(pos.side+':'+pos.ratio!==before){place();adopt();}});
  window.addEventListener('resize',function(){place();viewport();lockPage(state.open&&narrow());adopt();});
  place();adopt();
  var saved=store(CHAT_KEY);
  if(saved&&(saved.v===1||saved.v===2)&&Array.isArray(saved.m)){
   state.seq=typeof saved.n==='number'?saved.n:0;
   state.messages=saved.m.filter(function(m){return m&&typeof m.content==='string'&&(m.role==='user'||m.role==='assistant'||m.role==='note');}).slice(-60).map(function(m){var x={role:m.role,content:m.content,id:typeof m.id==='number'?m.id:++state.seq};if(m.a||saved.v===1)x.a=1;if(typeof m.to==='number')x.to=m.to;if(typeof m.at==='number')x.at=m.at;if(m.role==='user'&&Array.isArray(m.files)){var fs2=m.files.filter(function(f){return f&&(f.k==='i'||f.k==='t'||f.k==='z')&&typeof f.n==='string';}).slice(0,MAX_FILES).map(function(f){return {k:f.k,n:f.n.slice(0,120),z:typeof f.z==='number'?f.z:0,t:f.k==='i'&&THUMB_RE.test(f.t||'')?f.t:''};});if(fs2.length)x.files=fs2;}return x;});
   state.messages.forEach(function(m){if(m.id>state.seq)state.seq=m.id;});
  }
  if(saved&&saved.v===2&&saved.p&&TURN_RE.test(String(saved.p.turn))&&Array.isArray(saved.p.ids))state.pending={turn:saved.p.turn,ids:saved.p.ids.filter(function(n){return typeof n==='number';}),again:!!saved.p.again};
  if(saved&&saved.v===2&&saved.f&&!state.pending)fail(String(saved.f.code||'DEFAULT'),!!saved.f.retry);
  renderStatic();
  if(saved&&saved.open&&!narrow())setOpen(true,false);
  if(state.pending)poll(state.pending.turn);else if(!state.failed)schedule();
  armTip();
 }
 function start(enabled){if(!enabled||host)return;var go=function(){build();document.documentElement.setAttribute('data-ai','on');};if(document.body)go();else document.addEventListener('DOMContentLoaded',go,{once:true});}
 function boot(){
  var cached=store(CFG_KEY);
  if(cached&&typeof cached.t==='number'&&Date.now()-cached.t<CFG_TTL&&Date.now()>=cached.t){TRIAL_BOT=BOT_RE.test(cached.bot||'')?cached.bot:'';TRIAL_AT=TRIAL_BOT&&AT_RE.test(cached.at||'')?cached.at:'';HUMAN_TG=HANDLE_RE.test(cached.human||'')?cached.human:'';start(cached.enabled===true);return;}
  fetch(API+'config',{credentials:'omit',cache:'no-store',headers:{Accept:'application/json'},referrerPolicy:'no-referrer'}).then(function(r){return r.ok?r.json():null;}).then(function(data){var enabled=!!(data&&data.ok===true&&data.enabled===true);TRIAL_BOT=enabled&&BOT_RE.test(data.trialBot||'')?data.trialBot:'';TRIAL_AT=TRIAL_BOT&&AT_RE.test(data.trialAt||'')?data.trialAt:'';HUMAN_TG=enabled&&HANDLE_RE.test(data.humanTg||'')?data.humanTg:'';store(CFG_KEY,{t:Date.now(),enabled:enabled,bot:TRIAL_BOT,at:TRIAL_AT,human:HUMAN_TG});start(enabled);}).catch(function(){});
 }
 window.MUISupport={open:function(text){if(!host)return;setOpen(true);if(text&&input&&!state.pending){input.value=String(text).slice(0,MAX_INPUT);input.dispatchEvent(new Event('input'));}},close:function(){if(host)setOpen(false);}};
 if(document.readyState==='loading')document.addEventListener('DOMContentLoaded',boot,{once:true});else boot();
})();
