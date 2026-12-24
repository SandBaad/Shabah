class AllSetting {

    constructor(data) {
        this.webListen = "";
        this.webDomain = "";
        this.webPort = 54321;
        this.webCertFile = "";
        this.webKeyFile = "";
        this.webBasePath = "/";
        this.sessionMaxAge = "";
        this.pageSize = 0;
        this.expireDiff = "";
        this.trafficDiff = "";
        this.remarkModel = "-ieo";
        this.outboundTestUrl = "https://www.gstatic.com/generate_204";
        this.tgBotEnable = false;
        this.tgBotToken = "";
        this.tgBotChatId = "";
        this.tgRunTime = "@daily";
        this.tgBotBackup = false;
        this.tgBotLoginNotify = false;
        this.tgCpu = "";
        this.tgLang = "";
        this.subEnable = false;
        this.subListen = "";
        this.subPort = "2096";
        this.subPath = "/sub/";
        this.subJsonPath = "/json/";
        this.subDomain = "";
        this.subCertFile = "";
        this.subKeyFile = "";
        this.subUpdates = 0;
        this.subEncrypt = true;
        this.subPage = true;
        this.subTitle = "";
        this.subSupport = "";
        this.subAnnounce = "";
        this.smtpEnable = false;
        this.smtpHost = "";
        this.smtpPort = 587;
        this.smtpUser = "";
        this.smtpPass = "";
        this.smtpFrom = "";
        this.smtpName = "";
        this.smtpTo = "";
        this.smtpSecurity = "starttls";
        this.smtpEvents = "";
        this.tgEvents = "";
        this.notifyCpu = 90;
        this.notifyMemory = 90;
        this.subShowInfo = false;
        this.subURI = "";
        this.subJsonURI = "";
        this.subJsonMux = "";
        this.subJsonRules = "";
        this.ipBlockAfterRemove = false;

        this.timeLocation = "Asia/Tehran";

        if (data == null) {
            return
        }
        ObjectUtil.cloneProps(this, data);
    }

    equals(other) {
        return ObjectUtil.equals(this, other);
    }
}