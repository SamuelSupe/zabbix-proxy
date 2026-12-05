(function () {
    var bridge = this.__zbx_call;
    delete this.__zbx_call;
    var encode = Duktape.enc, decode = Duktape.dec;
    delete this.Duktape;
    function call(op, args) {
        var input = JSON.stringify({op: op, args: args}).replace(/[\u007f-\uffff]/g, function(c) {return '\\u' + ('0000' + c.charCodeAt(0).toString(16)).slice(-4);});
        var reply = bridge(input);
        var response = JSON.parse(typeof reply === 'string' ? reply : reply[0]);
        if (response.error) {throw new Error(response.error);}
        if (typeof reply !== 'string') {response.value.body = reply[1];}
        return response.value;
    }
    function binary(data) {
        if (typeof data === 'string') {return data;}
        if (data instanceof ArrayBuffer) {data = new Uint8Array(data);}
        if (data instanceof Uint8Array) {return [encode('base64', data)];}
        if (data && typeof data.length === 'number') {
            var bytes = new Uint8Array(Math.floor(Math.max(0, data.length || 0)));
            for (var i = 0; i < bytes.length; i++) {
                var value = data[i];
                if (value === undefined || value === null || (typeof value === 'number' && !isFinite(value))) {continue;}
                if (typeof value !== 'number' || value < 0 || value > 255 || Math.floor(value) !== value) {
                    throw new TypeError('invalid binary byte');
                }
                bytes[i] = value;
            }
            return [encode('base64', bytes)];
        }
        throw new TypeError('expected string or binary buffer');
    }
    this.Zabbix = {
        log: function(level, message) {call('log', [level, String(message)]);},
        sleep: function(delay) {call('sleep', [delay]);}
    };
    this.console = {
        log: function(object) {Zabbix.log(4, JSON.stringify(object));},
        warn: function(object) {Zabbix.log(3, JSON.stringify(object));},
        error: function(object) {Zabbix.log(2, JSON.stringify(object));}
    };
    this.btoa = function(data) {return call('btoa', [binary(data)]);};
    this.atob = function(data) {return new Uint8Array(decode('base64', call('atob', [String(data)])));};
    this.md5 = function(data) {return call('md5', [binary(data)]);};
    this.sha256 = function(data) {return call('sha256', [binary(data)]);};
    this.hmac = function(type, key, data) {return call('hmac', [type, binary(key), binary(data)]);};
    this.sign = function(type, key, data) {return call('sign', [type, String(key), binary(data)]);};
    this.XML = {
        query: function(data, expression) {return call('xml.query', [String(data), String(expression)]);},
        toJson: function(data) {return call('xml.toJson', [String(data)]);},
        fromJson: function(data) {return call('xml.fromJson', [String(data)]);}
    };
    this.HTTPAUTH_NONE = 0; this.HTTPAUTH_BASIC = 1; this.HTTPAUTH_DIGEST = 2; this.HTTPAUTH_NEGOTIATE = 4; this.HTTPAUTH_NTLM = 8;
    this.HttpRequest = function() {
        this._id = call('http.new', []); this._headers = []; this._headerSize = 0;
        this._proxy = null; this._auth = 0; this._user = ''; this._password = ''; this._response = {status: 0, headers: {}};
    };
    var p = HttpRequest.prototype;
    p.addHeader = function(value) {value = String(value); if (this._headerSize + value.length > 131072) {throw new Error('HTTP headers exceed 128 KiB');} this._headerSize += value.length; this._headers.push(value);};
    p.clearHeader = function() {this._headers = []; this._headerSize = 0;};
    p.setProxy = function(proxy) {this._proxy = String(proxy);};
    p.setHttpAuth = function(mask, user, password) {this._auth = mask; this._user = user === undefined ? '' : String(user); this._password = password === undefined ? '' : String(password);};
    p.getStatus = function() {return this._response.status;};
    p.getHeaders = function(asArray) {var result = {}; for (var name in this._response.headers) {var values = this._response.headers[name]; result[name] = asArray === true ? values : values[values.length - 1];} return result;};
    p.customRequest = function(method, url, data) {
        this._response = call('http.request', [this._id, String(method), String(url), data === undefined ? null : binary(data), this._headers, this._proxy, this._auth, this._user, this._password]);
        return this._response.body;
    };
    ['get', 'post', 'put', 'patch', 'delete', 'head', 'options', 'trace', 'connect'].forEach(function(method) {
        p[method] = function(url, data) {return this.customRequest(method.toUpperCase(), url, data);};
    });
}).call(this);
