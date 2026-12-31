# Changelog

The section named like config/version becomes the text of the release, and the
panel shows it before an update.

## 1.28.2

**Inbounds**

- The port of a new inbound is no longer left closed in silence. When ufw is on and keeps it closed, the panel says so right after you save and opens it with one button. From then on it opens the ports of inbounds you add and closes them when you delete them. Everything else that was closed before stays closed.
- On a new installation Shabah opens the ports of its inbounds in ufw from the start. If you told it to leave ufw alone, it still asks first. The firewall of your hosting company is separate: open the port there too if you use one.
- A new inbound has no client of its own any more. Until now one with a random name was made along with it and appeared on the Clients page. Clients made that way before are not touched: delete those you do not need there.

## 1.28.1

Update the main panel first, then the other servers from the Servers page.

**Servers**

- A tunnel no longer counts as down only because ping is dropped on the way. The panel then goes by the tunnel's own checks, or for a control link by the reports that come through it, and says "works, but answers no ping". A tunnel that really is down is still shown as down.
- "Test connection" answers within about four seconds. It could take most of a minute when ping got no answer.
- The ways "Call lookalike" and "Inside ping" come back by themselves after the entry server restarts. Until now they stayed dead until the main server was restarted.
- The boxes of the servers on the Overview page lead to the Servers page again, not to a 404.

**Reach**

- Learning no longer stands still for hours while strangers keep knocking. After ten minutes without trouble for your own clients it goes on, and the page says when a minute is not counted.
- Correction: the first model is ready after about four hours, but it can call a minute unusual only after the first comparison with earlier days, about three days in. The page now says so.

**The shabah command in the terminal**

- The numbers of the menu run from top to bottom. Several of them have changed, so look before you type a number from memory. Commands such as "shabah restart" are as before.
- The menu is there at once. Processor, memory, disk, traffic and state stay up to date while it is open, and a light passes over the ghost.

## 1.28.0

**Reach, the page that notices filtering**

- A new page: a map shows the way of every network to your server, direct and through each of your servers in Iran. A way that is blocked is red and ends where it stops. Click a network for its last 24 hours.
- Learning, new: small models learn on your own server what an ordinary minute looks like, how many connections begin and how many are turned away, and the page says when it is unlike other days. The first model speaks after about four hours, the second after three to four days, and what they learned survives a restart. A third one works only with checked examples that you put in by hand.
- Learning is off until you turn it on, under Reach, Learning. It needs a REALITY inbound over TCP. A helper without any other rights then looks at how connections to these inbounds begin. Addresses, names and contents are not kept, nobody is blocked and no notification is sent. In our test it took a quarter of one CPU core at 3.4 Gbit/s.
- At the door: strangers from a network your own clients use are yellow, not red. That is mostly an old config on somebody's phone. A visitor that gave no name is called that.
- What happened says how long something lasted.
- Strangers are also noticed when the log level of Xray is "info" or "debug".

**Servers**

- Control links: a line says why some servers have one and others do not.

## 1.27.0

Update every server of your network with this one: the main panel first, then the others from the Servers page.

**The address of your main server got blocked**

- Serve from the backup: with one button on the Servers page people are led to your backup server. It works with the domain of your subscription link. You change its DNS record yourself, or the panel does it through Cloudflare with a token that is used once and not kept. A map shows who serves, and the move counts as done only when the domain leads there from everywhere, your servers in Iran included. Tunnels are not touched, and the way back is the same button.
- Make the backup the main panel: when you will not go back, the two servers change places. Clients, configs, tunnels, entry servers, the Telegram bot and the settings go along, and the former main server becomes the backup. In our tests nobody was cut off and it took about a minute. It can be repeated with the next server.
- Links keep their names and their address, so apps do not notice. The address that was given up is left out of them.
- The new main server renews the certificate of the subscription itself. Port 80 has to be open there for that.
- A traffic budget for each server in Iran: enter the monthly limit and see how long it lasts at the present rate.

**Backup server**

- Setting one up starts by itself when you choose how it works, and a log shows each step: the copy, Xray, your entry servers, a website opened through it. It says plainly what was not tried.
- Routes go on for up to 30 days while the main server is silent, as long as the backup stands by them. Before it was 12 hours.
- What people do on the backup, such as new devices, reaches the main panel when it is back.
- Usage from the backup is counted for the right client also after a name was given to somebody else, a reset or a renewal, and a term that begins there begins at that moment.
- An IP limit counts both servers together while both serve.
- Certificates of joined servers are renewed by themselves. Before, a server would have dropped out of the network after a year.

**Fixed**

- Usage by config, for clients that came from 3x-ui: 3x-ui had one count per client, and all of it was shown at the first config. It is now a line of its own. Totals and quotas do not change.
- A certificate that was renewed on the server, by acme.sh for instance, is used within a minute. The panel and the subscription kept the old one until the next restart.
- Subscriptions answer much faster with many clients. In a test 500 at once took 2 seconds instead of 29, and none failed.
- The subscription server keeps its port when the panel restarts while its settings change.

**New**

- Lists: every list on the Lists page opens to show the links it comes from. Change them, add your own, check them, or go back to the defaults. All servers of the network use the same links.

## 1.26.1

After this update everybody has to log in to the panel once, with the same username and password. Your clients need to do nothing.

- Login: the panel keeps the password as a hash and never shows it again, also not in the terminal. A login ends for good with logging out, and all of them end with a new password, a change of two-step verification or passkeys, and a restored backup. A code from the authenticator app works once.
- Changes to who can get in (two-step verification, passkeys, access behind a login page, restoring a backup) ask for the password again if you logged in more than ten minutes ago.
- The database, the configuration of Xray and the backups made during an update can be read by root only.
- Restoring a backup: it counts only when Xray runs with it. Otherwise the panel says why, and everything is as it was; it can be restored anyway, to repair it there. A power cut in the middle brings the database from before back, a wrong file no longer cuts anybody off, and a server you have removed stays removed.
- Backups are complete also while somebody is using the panel, and hold nobody's login. If a backup for Telegram cannot be made, the bot says so and does not send half of it.
- When the panel restarts, it first finishes what is being saved and the subscriptions being sent.
- If the certificate you chose for the panel or the subscriptions cannot be read, they are no longer served to the outside without encryption. Until it is repaired they answer inside the server only, so a proxy there and an SSH tunnel still work. `shabah settings` says how to get in, and `shabah cert-off` goes on without a certificate. Clients stay connected. If you chose no certificate, nothing changes.
- A request over HTTP to a port with HTTPS is sent on in a way every app understands.
- Connections to the subscription server that do nothing are closed.
- Restarting Xray says so when Xray does not come up.
- The log shows as many lines as asked for. Blocked devices stay blocked, but their last address is forgotten after 90 days like all others.
- Installer: checks the download against its published checksum, and stops when the checksum cannot be fetched.
- `shabah setting -resetTwoFactor`, the way back in without your phone, works as the README says.
- Twelve libraries are up to date.
- Stopping or restarting Xray asks first, because it cuts everybody off. So does the menu in the terminal; commands like `shabah restart` do not.
- Changes to clients, inbounds and settings are saved completely or not at all, and Xray hears of them only afterwards. An edit that failed halfway, for instance because an inbound had been deleted while the form was open, could leave a client without configs.
- New keys are given to all configs of a client or to none.
- Usage: what could not be saved is counted with the next report instead of being lost. The last seconds before a client is renamed or gets another config count too, and so does what a backup server reports late under an old name or after its clock went back. A failed reset or deletion no longer doubles the total, and editing clients while traffic is being counted no longer loses some of it.
- Limits changed in the settings of a whole inbound take effect. A form that was open while a client's term began or was renewed does not begin it again.
- JSON subscription: an inbound with several addresses gives each of them its own TLS, SNI and fragment settings. The first one's leaked into the next.
- Filters stay on when their list cannot be read, and a list that arrived only in part is refused.
- Installer: going back to the previous version also brings back its service and its command, and keeps the database whole if the new version had crashed. ARMv5 and ARMv6 find their Xray. Building the Docker image from source stops when a download fails.

## 1.26.0

- Usage is kept until the client is deleted. Taking a config away or deleting an inbound used to delete what the client had used there; now it still counts for the total and the quota. Resets and automatic renewals start a new count, but the usage from before stays visible as "All time". The daily usage is no longer dropped after 90 days.
- Giving a config back asks which keys it should have: the same as before, so that the link the client already has works again, or new ones. It always got new keys until now.
- "Used so far" can be corrected when editing a client, for instance after restoring an older backup.
- Terminal: the logo is drawn with fine lines, close to the real one. The menu shows processor, memory, disk, traffic and how many people are online, and everything fits on the screen of a phone.
- Fixed: `shabah help` showed some commands as headings.

## 1.25.0

- Updates show how far they are. While a new version is being installed, every page has a progress line at the top, and its details list this panel and each server that follows, with a bar of its own: waiting, downloading, installing, ready, or what went wrong. It goes on after this panel has restarted, until the last server is done. The Servers page shows the same bars, also for Xray.
- The first server starts right after this panel is back, not half a minute later.
- Terminal: `shabah` has a new face. The logo, the state of panel, Xray and autostart at a glance, and a menu in groups that also fits a phone. The numbers are the same as before.
- Installer: the logo, a line for each step, a progress bar for the download, and the login in one place that is easy to copy. The output of the package manager stays out of the way unless something fails.
- Fixed: after an update the page could stay at "The panel is restarting" until it was reloaded by hand. When nothing answers for a while it also says what to do about an SSH tunnel that was cut.
- Devices: apps are recognised by one set of rules, tested with about fifty of them. Hiddify on Android and iPhone is no longer an "Unknown device", new iPhones and iPads have their names, computers and routers too when the app sends them. A device that was listed under a poorer name keeps its entry.
- A new version shows up within a few minutes when the panel is open. It took up to a quarter of an hour, or a press on "Check now".
- Xray Configs: "Family Protection" is gone. It only changed Xray's own DNS, which is not asked with the usual settings, so it blocked nothing. "Hide adult content" does that, for each client or for all. DNS servers it has set stay; they are under DNS.

## 1.24.0

- Clients: speed has a column of its own; click it to sort by it. In Persian the numbers were at the wrong end of the name.
- Fixed: a phone that lost its network without a word stayed online for good. It is offline after about four minutes now. The server asks silent connections whether anybody is there; phones that are only asleep answer. An inbound with keep-alive settings of its own keeps them.
- Fixed: with several devices on one account, the address of a device that had left could look online as long as another one was connected.
- Fixed: OpenWrt routers with PassWall were listed as a Windows PC with v2rayN 9.99.
- Fixed: after a tunnel had moved from GRE to another method, connections that clients had closed stayed open for two minutes. One client could reach the limit of 200 that way, and new connections were refused.

## 1.23.0

- A client whose VPN is on but who does nothing (asleep, for example) stays online. The panel sees that the connection is still there, also through an entry server, and says "Online, idle". Whoever switches the VPN off is offline within seconds, as before.
- Overview: how many are online now, how many of them are idle, and on which inbound. It replaces "n of m online" beside Direct.
- Overview and Servers say when a new stable Xray is out. Updating stays your decision, and covers all your servers as before.
- Tunnels: when a port is closed somewhere between two servers, the method that uses it moves to another port by itself. Until now it stayed red.
- A route that is switched off says so in the middle of its box.
- Firewall: `shabah firewall` no longer opens the panel's port when the panel is hidden, and asks first when that port is closed for the internet.
- Fixed: `shabah node leave` in the terminal crashed.
- Fixed: the `shabah` command waited for minutes on servers with big logs, and after showing the settings where ipify.org is blocked.
- An address of another x-ui (`.../panel/`) leads to the login page instead of an empty one.
- The command for moving from 3x-ui is gone again.

## 1.22.2

- `shabah move-3x`: a REALITY inbound with several server names gives out one of them at random, in 3x-ui as in Shabah. The comparison took that for a difference and stopped. Now it checks that both give out names the server knows, and that 3x-ui does not always give the same one.

## 1.22.1

- `shabah move-3x`: where 3x-ui writes a fixed address into the links of an inbound, that address comes along. 1.22.0 noticed the difference and stopped without changing anything.
- XHTTP settings of an inbound that came from 3x-ui (padding, xmux and the like) are part of its links, so clients can go on connecting.
- The comparison is stricter with XHTTP, and it names what differs more precisely.

## 1.22.0

- New: `shabah move-3x` takes over from the 3x-ui on the same server. Inbounds, keys, clients, ports, the panel's path, the login, the subscription address, outbounds and routing stay what they are, so nobody has to change anything.
- It looks first, while 3x-ui goes on running: the core config Shabah would run is compared with the one that runs, and every subscription with the one 3x-ui gives out. If anything would change, it says what, and does nothing. `shabah move-3x check` only looks.
- The change itself takes a few seconds. Afterwards ports and subscriptions are compared again, and if something is off, 3x-ui is started again by itself. `shabah move-3x back` returns to it at any later time; its files are only read.
- Nothing else changes in this version. If you do not use 3x-ui, there is no hurry to update.

## 1.21.1

- Clients who come in through an entry server keep their own address. Until now the panel showed the entry server for all of them. The entry tells the exit who each connection belongs to, sealed, so nobody on the way can read it. Addresses, blocking an address, the limit of addresses per client and the last address of a device now work behind a route as they do without one.
- This needs both servers on this version, and changes nothing about your inbounds or anybody's config. With an older version on one side everything goes on as before.
- Smart tunnels change over about twice as fast: roughly 3 to 4 seconds after a tunnel is cut. One late answer is followed by three more questions at once, so lost packets on a bad line do not count as a cut.
- Overview, Connections: only connections that are really open count. Ports that wait for somebody, connections closed a minute ago and talk inside the server are left out.
- Overview: "Xray memory" showed the panel's memory. Both are there now, each with what it really uses.
- Clients using XTLS Vision through a route no longer look offline during a long download.

## 1.21.0

- The same as 1.21.1, but its files were not published.

## 1.20.2

- Fixed: Log In could turn without end although the name and password were right. On a mobile network the browser may go on using a connection that is long dead; the login page now notices after a few seconds, opens a new one and signs you in. If the panel cannot be reached at all, it says so.
- Fixed: when the log service of the server stopped taking lines, everything in the panel that writes to the log stopped with it, Log In included, until a restart. Nothing waits for the log any more.
- When the database is busy, the login page says that. It used to call the password wrong.
- Should a request ever get no answer for 20 seconds, the panel writes down what it was doing in /etc/shabah/stuck.txt, so the cause can be found after a restart. The file stays on your server.
- With thousands of clients, an open Overview page takes about a quarter of the processor time it took, and a tenth of the data.

## 1.20.1

- The same as 1.20.2, but not all of its files were published.

## 1.20.0

- Smart tunnels: a private route has five ways to get through now, and changes over by itself when one is blocked. Besides GRE these are Website cover (looks like opening a real site, REALITY), QUIC with scrambled packets, Call lookalike (looks like the sound of an internet call) and Inside ping. The entry server checks them all the time, takes the next one within seconds, and goes back once the former has been fine for a while. It also notices when small things pass and longer ones are held back.
- The exit server still opens no new port to the world: it calls the entry, and connections come back over that call. Keys and ports differ for every pair of servers. The new ways run apart from the core that serves clients, which is never restarted for them.
- Servers, Smart tunnels: one switch turns this on or off. Off, you pick the method yourself in the route's window. It is on after the update, and GRE stays the first choice, so nothing changes for users until it is blocked.
- Backup of the main server: open a server abroad under Servers and choose Always on or Asleep. It gets the same configs, clients, keys, rules and subscription links, and a change is there within seconds without cutting anybody off. "Always on" serves users along with the main server. "Asleep" serves nobody until the main server dies or its address is blocked in Iran, then wakes by itself.
- One subscription link holds both servers. Users of a route need nothing at all: the entry server takes them to the backup within seconds. Others get there if their app chooses the best server by itself. A quota counts what is used on both together.
- If the main server is gone for good, the backup can be made independent and goes on as a full panel. Switched off as a backup, it gets back the configs it had before.
- A server that belongs to a main panel has one page now: users, this server, the tunnel with its method and ping, and the main panel.
- The other servers have to be updated too before they can do these things. A WARP outbound cannot be used on both servers at the same time.

## 1.19.0

- Settings, Lists: every list that rules and filters go by in one place, with its age, one button that updates everything, and a switch to do it every night. New lists are taken over while everybody stays connected, and a damaged or half-empty list is refused. The other servers of the network update along.
- Routing: with something typed in a field, all lists are searched (countries, companies, apps: about 1,800). New choices are malware, phishing, coin miners and adult sites.
- Routing, Ready-made rules: close every connection to China or to Russia, as for Iran, and close harmful sites.
- A server in Iran that belongs to a main panel only passes connections on. Its panel now shows just that: no configs, clients, rules or other pages, and neither Xray nor the subscription server runs there. The main panel can allow it configs of its own (Servers, tap the server). If it already has configs, they keep working and only new ones are refused.
- Removing a server also removes its routes.

## 1.18.0

- Ad blocking moved from the Clients page to Settings, Ads and children.
- New there: Hide adult content, meant for children. Adult sites do not open, and Google, Bing and DuckDuckGo search in safe mode. Only the admin decides; clients have no switch for it. It cannot look inside apps like Telegram or X.
- Adding or editing a client: a switch for each of the two, as long as it is on in Settings.
- Routing, Ready-made rules: "Close every connection to Iran" blocks Iranian sites, apps and IP addresses, also names that only turn out to live in Iran when they are opened. So nobody there sees the address of the server on a visit.
- Routing, Ready-made rules: "Prevent abuse reports" closes torrents and the ports used for spam and attacks. Your own rules can be imported in the same place.

## 1.17.0

- Ad blocking: ads and trackers in websites and apps are blocked on the server, and clients install nothing. Turn it on under Clients, Ad blocking, for everyone or only for those who want it.
- Clients get a switch of their own on their subscription page. It works within seconds and does not interrupt anybody.
- "Update the list" fetches the newest list of ad addresses. A broken or half-empty list never replaces a good one. The lists come from HaGeZi and PersianBlocker.
- Ads inside YouTube stay: they come from the same address as the video, so no server can tell them apart.
- Overview: "Since boot" and the speed count only what really goes over the internet. Traffic inside the server, and private tunnels a second time, were counted too.
- Overview: the peak is marked on the higher of the two lines, and its label no longer covers a line.
- Reach: scanners in Iranian data centres that knock on a server in Iran are no longer listed as an operator.
- The update window asks GitHub by itself when it is opened.
- Clients on phones: "Expires in Never" is now "Expiry Never".

## 1.16.1

- The ghost in the mark has no eyes any more: in the header, on the login page, in the browser tab and while a page loads.

## 1.16.0

- A new mark: a ghost drawn with one open line, next to the name SHABAH. It is in the header, on the login page and in the browser tab.
- The panel is black and white now. In dark mode the background is graphite grey, not black. Green, amber and red stay where they mean good, careful and bad.
- The login page is simpler: the mark, then username and password. The ghost closes its eyes while the password is typed.
- The subscription page of clients has the same colours.
- The name is written SHABAH in Persian too.

## 1.15.1

- Reach: a client who connects from an address the panel has not seen before is counted. Before, a single long connection from a new address was left out, so the line "Direct" could be missing.
- Reach: apps that keep one connection open for hours keep counting.
- Reach: fetching the subscription through another server no longer counts as a client's connection through that server.
- Reach, At the door: once an hour the panel knocks on its own REALITY inbound without a key, and says whether it was heard. So "Nobody at the door" can be trusted.
- Fixed: the Group field showed two frames, one inside the other.

## 1.15.0

- New page, Reach: it notices filtering early and says why it thinks so. Nothing has to be set up, and clients do not have to do anything.
- Connections: it sees when connections of a mobile or home network open and then stop at the same point, on this server and on the servers that pass traffic on to it. One phone with bad reception does not count, and neither does how much people use.
- At the door: it notes who connects to a REALITY inbound without a valid key, and stands out when somebody inside Iran already knows the name the server hides behind.
- Routes of the world: it asks RIPE whether the large networks of Iran can still be found. In June 2025 and January 2026 their IPv6 routes were gone before the country was cut off.
- From inside Iran: a joined server there tries a few public addresses abroad every minute. Your own servers are never among them.
- One of these alone means "watch out", several at once mean danger. It can tell you by Telegram or e-mail; that is off until you turn it on in Settings, Notifications.
- What it records stays on your servers for two weeks. It can be turned off at the bottom of the page.

## 1.14.3

- Fixed: Inbounds, and to a lesser degree Outbounds, froze for many seconds on phones that run scripts without acceleration, such as an iPhone in Lockdown Mode. Large forms are now read about 150 times faster there, and every page opens in about half a second.

## 1.14.2

- Changing between the pages of the panel no longer waits for the network. The browser keeps the pages and only asks for the values, so a slow or lost connection does not leave you on the old page. After an update it fetches the new ones by itself.
- The tapped tab is marked at once.
- A list that gets no answer within two and a half seconds is asked for again.
- Fixed: texts could come in the wrong language when two people with different languages used the panel at the same moment.

## 1.14.1

- Fixed: after a device was blocked with "cut off now" and unblocked again, nothing connected any more. Its configs now work again at once. If another device already uses the new keys, the panel says that the subscription has to be updated.
- Cutting off a device, turning a client off, deleting one, or running out of traffic or time now also ends what is already running, such as a long download, without interrupting others.
- Outbounds explain what they are for, and the one that throws traffic away is no longer shown as unreachable.
- The setting for the names of the configs says what it does.

## 1.14.0

- A page for clients: whoever opens a subscription link in a browser sees their traffic, end date, QR code and the apps to install, in English or Persian. Apps still get the configs. Turn it off in Settings, Subscription.
- Clash and Mihomo apps get a ready profile from the same subscription link.
- Give the subscription a name, a support link and an announcement.
- Subscriptions can be fetched through another server of your network, for when the main server is filtered. Off unless you choose a server in Settings, Subscription.
- Notifications by e-mail through your own mail account, and new ones for Telegram: login, failed login, busy processor, full memory, Xray stopped, a server went offline, a client is about to run out or ran out. Nothing is sent until you set it up in Settings, Notifications.

## 1.13.0

- Groups: put clients in groups, filter by group, see each group's traffic, rename or remove a group.
- Change many clients at once: group, more days or GB, add or remove configs, turn on or off, reset, copy links, delete.
- Sort clients by name, group, online, speed, traffic, end date or last connection, and inbounds by name, port, online, speed or traffic. The panel remembers the choice.
- Clear the list of a client's devices or addresses; what is blocked stays blocked.

## 1.12.0

- Live download and upload speed of every client and every inbound.
- An inbound that clients reach through another server is marked as a tunnel, with its state and the address clients connect to.
- Subscriptions are on from the start on a new panel, under an address nobody can guess. Their port opens and closes in the managed firewall together with them, and changes work at once, without restarting the panel.
- A busy subscription port no longer stops the whole panel.
- Fixed: the chosen entry of a list was unreadable, and the loading sign pushed the page down.

## 1.11.1

- Fixed: a route stayed "Down" when its inbound listened on the tunnel address and the panel manages the firewall. The port is now opened for that tunnel only.
- A route that does not work says why: no inbound on that port, the inbound is off, or it listens on another address.
- After an update of the main panel you are always asked whether the connected servers get it too; none of them updates by itself any more unless you turn that on in Servers.
- An update no longer logs anybody out, also when it comes from a version before 1.10.3.
- Pages appear with their values already in place: no more "Xray is stopped" for a moment after a refresh. If the panel does not answer, the page says so and keeps trying instead of showing errors.

## 1.11.0

- Inbounds: the selected inbound shows what it is (port, protocol, transport, security, SNI, path, usage) and how many clients it has, instead of listing every name. "See clients" opens exactly those clients.
- The network chart is recorded all the time, so the last five minutes are there as soon as you log in.
- Page headings are the page's name; the number of clients online is a plain line above the list.
- A client with several configs is counted once on every page.

## 1.10.3

- The login page no longer tells a stranger which panel this is: the name, the version and the file and cookie names that gave it away are gone. Everybody has to log in once more after this update.

## 1.10.2

- Connecting servers is simpler: enter only the new server's IP. It connects directly, and if that is filtered, through a GRE tunnel by itself.
- Entering the wrong server's IP is refused with an explanation, and a wrong address saved earlier is ignored.
- The firewall managed by the panel now also lets the tunnels in.
- Tunnels stay open after a restart even if nobody opens the Servers page.
- Clear messages in both languages when a server cannot be reached.
- Example names, addresses and domains are gone from all fields; the login page no longer shows the server's IP.

## 1.10.1

- Example addresses in the Servers page are neutral now.
- Everything from 1.10.0, below.

## 1.10.0

- A client shows as online within a second of turning the VPN on, and pages change by themselves without a refresh.
- Long downloads with XTLS Vision no longer look like the client has left.
- The panel watches GitHub, shows a bar at the top with both version numbers when an update is out, and installs it with one button.
- Choose whether all connected servers are updated too or only the main panel.
- Two channels: Stable for finished versions, Dev for test versions.
