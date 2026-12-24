axios.defaults.headers.post['Content-Type'] = 'application/x-www-form-urlencoded; charset=UTF-8';
axios.defaults.headers.common['X-Requested-With'] = 'XMLHttpRequest';

axios.interceptors.request.use(
    (config) => {
        if (config.data instanceof FormData) {
            config.headers['Content-Type'] = 'multipart/form-data';
        } else {
            config.data = Qs.stringify(config.data, {
                arrayFormat: 'repeat',
            });
        }
        return config;
    },
    (error) => Promise.reject(error),
);

axios.interceptors.response.use(
    (response) => {
        // The browser may have kept this page from before an update. Asked for without
        // its version, it always comes from the server. Once per version, and only while
        // the page is opening, so nothing typed gets lost.
        const now = response.headers && response.headers['x-pages'];
        if (now && typeof pagesVersion === 'string' && pagesVersion && now !== pagesVersion && performance.now() < 15000) {
            let tried = '';
            try { tried = sessionStorage.getItem('pagesTried'); sessionStorage.setItem('pagesTried', now + location.pathname); } catch (e) { tried = now + location.pathname; }
            if (tried !== now + location.pathname) { location.reload(); return new Promise(() => {}); }
        }
        return response;
    },
    (error) => {
        if (error.response) {
            const statusCode = error.response.status;
            // Check the status code
            if (statusCode === 401) { // Unauthorized
                window.location.reload();
                return new Promise(() => {}); // the page is leaving: no error on top of it
            }
        }
        return Promise.reject(error);
    }
);
