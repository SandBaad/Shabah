const supportLangs = [
    {
        name: 'English',
        value: 'en-US',
        icon: '🇺🇸',
    },
    {
        name: 'فارسی',
        value: 'fa-IR',
        icon: '🇮🇷',
    },
];

function getLang() {
    let lang = getCookie('lang');

    // languages that were removed (zh, ru, vi) fall back to English
    if (lang && !isSupportLang(lang)) {
        setCookie('lang', 'en-US');
        lang = 'en-US';
    }

    if (!lang) {
        if (window.navigator) {
            lang = window.navigator.language || window.navigator.userLanguage;

            if (lang && lang.toLowerCase().indexOf('fa') === 0) lang = 'fa-IR';
            if (isSupportLang(lang)) {
                setCookie('lang', lang);
            } else {
                setCookie('lang', 'en-US');
                window.location.reload();
            }
        } else {
            setCookie('lang', 'en-US');
            window.location.reload();
        }
    }

    return lang;
}

function setLang(lang) {
    if (!isSupportLang(lang)) {
        lang = 'en-US';
    }

    setCookie('lang', lang);
    window.location.reload();
}

function isSupportLang(lang) {
    for (l of supportLangs) {
        if (l.value === lang) {
            return true;
        }
    }

    return false;
}
