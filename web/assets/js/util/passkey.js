// Helpers for passkey (WebAuthn) ceremonies. Binary fields travel as base64url.
const PasskeyUtil = {
    supported() {
        return window.isSecureContext && !!window.PublicKeyCredential && !!navigator.credentials;
    },
    toBuf(s) {
        s = s.replace(/-/g, '+').replace(/_/g, '/');
        while (s.length % 4) s += '=';
        const bin = atob(s), out = new Uint8Array(bin.length);
        for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
        return out.buffer;
    },
    toB64(buf) {
        const b = new Uint8Array(buf);
        let s = '';
        for (let i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
        return btoa(s).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
    },
    // JSON POST that bypasses the panel's form encoding; shows the message like HttpUtil.
    async postJSON(url, body) {
        let msg;
        try {
            const r = await fetch(basePath + url, {
                method: 'POST', credentials: 'same-origin',
                headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'XMLHttpRequest' },
                body: JSON.stringify(body),
            });
            const d = await r.json();
            msg = new Msg(d.success, d.msg, d.obj);
        } catch (e) {
            msg = new Msg(false, e.toString());
        }
        HttpUtil._handleMsg(msg);
        return msg;
    },
    prepareCreation(options) {
        const pub = options.publicKey;
        pub.challenge = this.toBuf(pub.challenge);
        pub.user.id = this.toBuf(pub.user.id);
        (pub.excludeCredentials || []).forEach(c => c.id = this.toBuf(c.id));
        return pub;
    },
    prepareRequest(options) {
        const pub = options.publicKey;
        pub.challenge = this.toBuf(pub.challenge);
        (pub.allowCredentials || []).forEach(c => c.id = this.toBuf(c.id));
        return pub;
    },
    attestationJSON(cred) {
        return {
            id: cred.id, rawId: this.toB64(cred.rawId), type: cred.type,
            response: {
                clientDataJSON: this.toB64(cred.response.clientDataJSON),
                attestationObject: this.toB64(cred.response.attestationObject),
                transports: cred.response.getTransports ? cred.response.getTransports() : [],
            },
        };
    },
    assertionJSON(cred) {
        return {
            id: cred.id, rawId: this.toB64(cred.rawId), type: cred.type,
            response: {
                clientDataJSON: this.toB64(cred.response.clientDataJSON),
                authenticatorData: this.toB64(cred.response.authenticatorData),
                signature: this.toB64(cred.response.signature),
                userHandle: cred.response.userHandle ? this.toB64(cred.response.userHandle) : null,
            },
        };
    },
};
