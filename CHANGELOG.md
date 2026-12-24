# Changelog

The section named like config/version becomes the text of the release, and the
panel shows it before an update.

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
