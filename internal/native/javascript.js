(function () {
    var bridge = this.__zbx_call;
    delete this.__zbx_call;
    var encode = Duktape.enc, decode = Duktape.dec;
    delete this.Duktape;
    var _JSONStringify = JSON.stringify, _JSONParse = JSON.parse;
    var _String = String, _Error = Error, _TypeError = TypeError;
    var _ArrayBuffer = ArrayBuffer, _Uint8Array = Uint8Array;
    var _floor = Math.floor, _max = Math.max, _isFinite = isFinite;
    var _replace = String.prototype.replace, _slice = String.prototype.slice;
    var _charCodeAt = String.prototype.charCodeAt, _toUpperCase = String.prototype.toUpperCase;
    var _toString = Number.prototype.toString;
    var _hasOwn = Object.prototype.hasOwnProperty, _defineProperty = Object.defineProperty;
    var _push = Array.prototype.push;
    function call(op, args) {
        var raw = _JSONStringify({op: op, args: args});
        if (raw.length > 50331648) {throw new _Error('JavaScript native bridge request exceeds 48 MiB');}
        var input = _replace.call(raw, /[\u007f-\uffff]/g, function(c) {return '\\u' + _slice.call('0000' + _toString.call(_charCodeAt.call(c, 0), 16), -4);});
        var reply = bridge(input);
        var response = _JSONParse(typeof reply === 'string' ? reply : reply[0]);
        if (_hasOwn.call(response, 'error') && response.error) {throw new _Error(response.error);}
        if (typeof reply !== 'string') {_defineProperty(response.value, 'body', {value: reply[1], enumerable: true, writable: true, configurable: true});}
        return response.value;
    }
    function binary(data) {
        if (typeof data === 'string') {return data;}
        if (data instanceof _ArrayBuffer) {data = new _Uint8Array(data);}
        if (data instanceof _Uint8Array) {return [encode('base64', data)];}
        if (data && typeof data.length === 'number') {
            var bytes = new _Uint8Array(_floor(_max(0, data.length || 0)));
            for (var i = 0; i < bytes.length; i++) {
                var value = data[i];
                if (value === undefined || value === null || (typeof value === 'number' && !_isFinite(value))) {continue;}
                if (typeof value !== 'number' || value < 0 || value > 255 || _floor(value) !== value) {
                    throw new _TypeError('invalid binary byte');
                }
                bytes[i] = value;
            }
            return [encode('base64', bytes)];
        }
        throw new _TypeError('expected string or binary buffer');
    }
    function writeLog(level, message) {call('log', [level, _String(message)]);}
    this.Zabbix = {
        log: writeLog,
        sleep: function(delay) {call('sleep', [delay]);}
    };
    this.console = {
        log: function(object) {writeLog(4, _JSONStringify(object));},
        warn: function(object) {writeLog(3, _JSONStringify(object));},
        error: function(object) {writeLog(2, _JSONStringify(object));}
    };
    this.btoa = function(data) {return call('btoa', [binary(data)]);};
    this.atob = function(data) {return new _Uint8Array(decode('base64', call('atob', [_String(data)])));};
    this.md5 = function(data) {return call('md5', [binary(data)]);};
    this.sha256 = function(data) {return call('sha256', [binary(data)]);};
    this.hmac = function(type, key, data) {return call('hmac', [type, binary(key), binary(data)]);};
    this.sign = function(type, key, data) {return call('sign', [type, _String(key), binary(data)]);};
    this.XML = {
        query: function(data, expression) {return call('xml.query', [_String(data), _String(expression)]);},
        toJson: function(data) {return call('xml.toJson', [_String(data)]);},
        fromJson: function(data) {return call('xml.fromJson', [_String(data)]);}
    };
    this.HTTPAUTH_NONE = 0; this.HTTPAUTH_BASIC = 1; this.HTTPAUTH_DIGEST = 2; this.HTTPAUTH_NEGOTIATE = 4; this.HTTPAUTH_NTLM = 8;
    this.HttpRequest = function() {
        this._id = call('http.new', []); this._headers = []; this._headerSize = 0;
        this._proxy = null; this._auth = 0; this._user = ''; this._password = ''; this._response = {status: 0, headers: {}};
    };
    var p = HttpRequest.prototype;
    p.addHeader = function(value) {value = _String(value); if (this._headerSize + value.length > 131072) {throw new _Error('HTTP headers exceed 128 KiB');} this._headerSize += value.length; _push.call(this._headers, value);};
    p.clearHeader = function() {this._headers = []; this._headerSize = 0;};
    p.setProxy = function(proxy) {this._proxy = _String(proxy);};
    p.setHttpAuth = function(mask, user, password) {this._auth = mask; this._user = user === undefined ? '' : _String(user); this._password = password === undefined ? '' : _String(password);};
    p.getStatus = function() {return this._response.status;};
    p.getHeaders = function(asArray) {
        var result = {};
        var headers = this._response.headers;
        for (var name in headers) {
            if (!_hasOwn.call(headers, name)) {continue;}
            var values = headers[name];
            _defineProperty(result, name, {
                value: asArray === true ? values : values[values.length - 1],
                enumerable: true,
                writable: true,
                configurable: true
            });
        }
        return result;
    };
    p.customRequest = function(method, url, data) {
        this._response = call('http.request', [this._id, _String(method), _String(url), data === undefined ? null : binary(data), this._headers, this._proxy, this._auth, this._user, this._password]);
        return this._response.body;
    };
    ['get', 'post', 'put', 'patch', 'delete', 'head', 'options', 'trace', 'connect'].forEach(function(method) {
        var upper = _toUpperCase.call(method);
        p[method] = function(url, data) {return this.customRequest(upper, url, data);};
    });
}).call(this);
