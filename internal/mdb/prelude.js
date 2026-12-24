// The functions of the shell. The native functions are $run, $open, $value,
// $print, $format, $ejson, $parse and $batch.
(function (global, $) {
  "use strict";
  const hidden = (o, k, v) => Object.defineProperty(o, k, { value: v, enumerable: false, writable: true, configurable: true });
  const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
  const own = (o) => Object.assign({}, o);
  const need = (v, what) => { if (v === undefined || v === null) throw new TypeError(what + " is missing"); return v; };
  const update = (u) => {
    if (Array.isArray(u)) return u;
    const k = isObject(u) ? Object.keys(u) : [];
    if (!k.length || k[0][0] !== "$") throw new TypeError("The update needs an operator such as $set");
    return u;
  };
  const replacement = (u) => {
    if (!isObject(u) || (Object.keys(u)[0] || "")[0] === "$") throw new TypeError("The replacement must be a document without operators");
    return u;
  };
  const pick = (o, names) => { const out = {}; for (const n of names) if (o && o[n] !== undefined) out[n] = o[n]; return out; };
  const byId = (f) => (f === undefined ? {} : isObject(f) && !$.isType(f) ? f : { _id: f });

  class Cursor {
    constructor(db, make, sizes) {
      hidden(this, "$db", db); hidden(this, "$make", make); hidden(this, "$sizes", sizes);
      hidden(this, "$o", {}); hidden(this, "$f", null); hidden(this, "$c", null);
    }
    $cursor() { if (!this.$c) hidden(this, "$c", $.open(this.$db, this.$make(this.$o))); return this.$c; }
    $set(k, v) { if (this.$c) throw new Error("The cursor already started"); this.$o[k] = v; return this; }
    hasNext() { return this.$cursor().hasNext(); }
    next() {
      if (!this.hasNext()) throw new Error("The cursor has no more documents");
      const d = this.$cursor().next();
      return this.$f ? this.$f(d) : d;
    }
    tryNext() { return this.hasNext() ? this.next() : null; }
    toArray() { const out = []; while (this.hasNext()) out.push(this.next()); return out; }
    forEach(f) { while (this.hasNext()) if (f(this.next()) === false) break; }
    map(f) { const old = this.$f; hidden(this, "$f", old ? (d) => f(old(d)) : f); return this; }
    itcount() { let n = 0; while (this.hasNext()) { this.next(); n++; } return n; }
    close() { if (this.$c) this.$c.close(); }
    isClosed() { return !!this.$c && !this.$c.hasNext(); }
    isExhausted() { return this.isClosed(); }
    batchSize(n) { return this.$set("batchSize", n); }
    maxTimeMS(n) { return this.$set("maxTimeMS", n); }
    comment(s) { return this.$set("comment", s); }
    collation(c) { return this.$set("collation", c); }
    hint(h) { return this.$set("hint", h); }
    readConcern(l) { return this.$set("readConcern", { level: l }); }
    readPref() { return this; }
    pretty() { return this; }
    explain(v) { return $.run(this.$db, { explain: this.$make(this.$o), verbosity: v === undefined || v === true ? "queryPlanner" : v }); }
    [Symbol.iterator]() { return { next: () => (this.hasNext() ? { value: this.next(), done: false } : { value: undefined, done: true }) }; }
  }
  class FindCursor extends Cursor {
    sort(s) { return this.$set("sort", s); }
    limit(n) { return this.$set("limit", n); }
    skip(n) { return this.$set("skip", n); }
    projection(p) { return this.$set("projection", p); }
    project(p) { return this.$set("projection", p); }
    min(v) { return this.$set("min", v); }
    max(v) { return this.$set("max", v); }
    let(v) { return this.$set("let", v); }
    returnKey(v) { return this.$set("returnKey", v !== false); }
    showRecordId(v) { return this.$set("showRecordId", v !== false); }
    allowDiskUse(v) { return this.$set("allowDiskUse", v !== false); }
    allowPartialResults(v) { return this.$set("allowPartialResults", v !== false); }
    noCursorTimeout(v) { return this.$set("noCursorTimeout", v !== false); }
    count() { return this.$sizes(pick(this.$o, ["hint", "collation", "maxTimeMS"])); }
    size() { return this.$sizes(pick(this.$o, ["hint", "collation", "maxTimeMS", "skip", "limit"])); }
  }

  const findOptions = ["projection", "sort", "skip", "limit", "hint", "collation", "maxTimeMS", "batchSize", "comment", "let", "min", "max",
    "returnKey", "showRecordId", "allowDiskUse", "allowPartialResults", "noCursorTimeout", "readConcern"];
  const writeOptions = ["writeConcern", "let", "comment", "maxTimeMS", "bypassDocumentValidation"];

  class Collection {
    constructor(db, name) { hidden(this, "$database", db); hidden(this, "$name", name); }
    $run(cmd) { return $.run(this.$database.$name, cmd); }
    getName() { return this.$name; }
    getFullName() { return this.$database.$name + "." + this.$name; }
    getDB() { return this.$database; }
    toString() { return this.getFullName(); }
    getCollection(n) { return this.$database.getCollection(this.$name + "." + n); }

    find(filter, projection, options) {
      const f = byId(filter), o = pick(options, findOptions);
      if (projection) o.projection = projection;
      const c = new FindCursor(this.$database.$name, (o) => Object.assign({ find: this.$name, filter: f }, o), (o) => this.countDocuments(f, o));
      Object.assign(c.$o, o);
      return c;
    }
    findOne(filter, projection, options) {
      const c = this.find(filter, projection, options).limit(1);
      return c.hasNext() ? c.next() : null;
    }
    aggregate(pipeline, ...rest) {
      let stages = pipeline === undefined ? [] : pipeline, options = rest[0];
      if (!Array.isArray(stages)) { stages = [stages, ...rest]; options = undefined; }
      if (options && options.explain) {
        const o = own(options); delete o.explain;
        return this.aggregate(stages, o).explain(options.explain);
      }
      const last = stages[stages.length - 1] || {};
      const c = new Cursor(this.$database.$name, (o) => {
        const all = Object.assign({}, options, o), cursor = {};
        if (all.batchSize !== undefined) { cursor.batchSize = all.batchSize; delete all.batchSize; }
        return Object.assign({ aggregate: this.$name, pipeline: stages, cursor }, all);
      });
      if (last.$out || last.$merge) { c.hasNext(); } // it writes also if nobody reads it
      return c;
    }
    countDocuments(filter, options) {
      const o = own(options), stages = [{ $match: byId(filter) }];
      if (o.skip) stages.push({ $skip: o.skip });
      if (o.limit) stages.push({ $limit: o.limit });
      delete o.skip; delete o.limit;
      stages.push({ $group: { _id: 1, n: { $sum: 1 } } });
      const c = this.aggregate(stages, o);
      return c.hasNext() ? Number(c.next().n) : 0;
    }
    estimatedDocumentCount(options) { return Number(this.$run(Object.assign({ count: this.$name }, options)).n); }
    count(filter, options) { return filter ? this.countDocuments(filter, options) : this.estimatedDocumentCount(options); }
    distinct(field, filter, options) {
      return this.$run(Object.assign({ distinct: this.$name, key: need(field, "The field"), query: filter || {} }, options)).values;
    }

    insertOne(doc, options) {
      if (!isObject(doc)) throw new TypeError("insertOne needs a document");
      const r = $.batch(this.$database.$name, { insert: this.$name, ordered: true, ...pick(options, writeOptions) }, "documents", [doc]);
      return { acknowledged: true, insertedId: r.ids[0] };
    }
    insertMany(docs, options) {
      if (!Array.isArray(docs)) throw new TypeError("insertMany needs an array of documents");
      const ordered = !(options && options.ordered === false);
      const r = $.batch(this.$database.$name, { insert: this.$name, ordered, ...pick(options, writeOptions) }, "documents", docs);
      return { acknowledged: true, insertedIds: r.ids };
    }
    insert(docs, options) { return this.insertMany(Array.isArray(docs) ? docs : [docs], options); }

    $update(filter, u, options, multi) {
      const o = options || {};
      const r = this.$run({ update: this.$name, updates: [{ q: need(filter, "The filter"), u, multi, upsert: !!o.upsert, ...pick(o, ["arrayFilters", "collation", "hint", "sort"]) }], ...pick(o, writeOptions) });
      const id = r.upserted && r.upserted.length ? r.upserted[0]._id : null;
      return { acknowledged: true, insertedId: id, matchedCount: r.n - (id === null ? 0 : 1), modifiedCount: r.nModified, upsertedCount: id === null ? 0 : 1 };
    }
    updateOne(f, u, o) { return this.$update(f, update(u), o, false); }
    updateMany(f, u, o) { return this.$update(f, update(u), o, true); }
    replaceOne(f, u, o) { return this.$update(f, replacement(u), o, false); }
    update(f, u, o) {
      const k = isObject(u) ? Object.keys(u) : ["$"];
      return this.$update(f, k.length && k[0][0] === "$" ? u : replacement(u), o, !!(o && o.multi));
    }
    $delete(filter, options, limit) {
      const o = options || {};
      const r = this.$run({ delete: this.$name, deletes: [{ q: need(filter, "The filter"), limit, ...pick(o, ["collation", "hint"]) }], ...pick(o, writeOptions) });
      return { acknowledged: true, deletedCount: r.n };
    }
    deleteOne(f, o) { return this.$delete(f, o, 1); }
    deleteMany(f, o) { return this.$delete(f, o, 0); }
    remove(f, o) { return this.$delete(f, o, o === true || (o && o.justOne) ? 1 : 0); }

    $modify(filter, options, more) {
      const o = options || {};
      const cmd = { findAndModify: this.$name, query: need(filter, "The filter"), ...more, ...pick(o, ["sort", "collation", "hint", "arrayFilters", ...writeOptions]) };
      if (o.projection) cmd.fields = o.projection;
      if (!more.remove) { cmd.upsert = !!o.upsert; cmd.new = o.returnDocument === "after" || o.returnNewDocument === true || o.new === true; }
      const r = this.$run(cmd);
      return r.value === undefined ? null : r.value;
    }
    findOneAndUpdate(f, u, o) { return this.$modify(f, o, { update: update(u) }); }
    findOneAndReplace(f, u, o) { return this.$modify(f, o, { update: replacement(u) }); }
    findOneAndDelete(f, o) { return this.$modify(f, o, { remove: true }); }
    findAndModify(o) { return this.$run(Object.assign({ findAndModify: this.$name }, o)).value; }

    bulkWrite(ops, options) {
      const out = { acknowledged: true, insertedCount: 0, insertedIds: {}, matchedCount: 0, modifiedCount: 0, deletedCount: 0, upsertedCount: 0, upsertedIds: {} };
      const errors = [];
      ops.forEach((op, i) => {
        if (errors.length && !(options && options.ordered === false)) return;
        try {
          const [k] = Object.keys(op), v = op[k];
          if (k === "insertOne") { out.insertedIds[i] = this.insertOne(v.document).insertedId; out.insertedCount++; }
          else if (k === "deleteOne" || k === "deleteMany") out.deletedCount += this[k](v.filter, v).deletedCount;
          else if (k === "updateOne" || k === "updateMany" || k === "replaceOne") {
            const r = this[k](v.filter, k === "replaceOne" ? v.replacement : v.update, v);
            out.matchedCount += r.matchedCount; out.modifiedCount += r.modifiedCount;
            if (r.upsertedCount) { out.upsertedCount++; out.upsertedIds[i] = r.insertedId; }
          } else throw new TypeError("Unknown operation " + k);
        } catch (e) { errors.push("Operation " + i + ": " + (e.message || e)); }
      });
      if (errors.length) throw new Error(errors.join("\n") + "\nDone before: " + $.format(out));
      return out;
    }

    createIndex(keys, options, quorum) { return this.createIndexes([keys], options, quorum)[0]; }
    createIndexes(list, options, quorum) {
      const o = own(options);
      if (quorum !== undefined && isObject(quorum)) Object.assign(o, quorum);
      const indexes = list.map((keys) => {
        if (typeof keys === "string") keys = { [keys]: 1 };
        return { key: keys, name: Object.keys(keys).map((k) => k + "_" + $.text(keys[k])).join("_"), ...o };
      });
      this.$run({ createIndexes: this.$name, indexes });
      return indexes.map((i) => i.name);
    }
    ensureIndex(k, o) { return this.createIndex(k, o); }
    getIndexes() { return new Cursor(this.$database.$name, () => ({ listIndexes: this.$name })).toArray(); }
    getIndices() { return this.getIndexes(); }
    getIndexKeys() { return this.getIndexes().map((i) => i.key); }
    dropIndex(i) { if (i === "*") throw new Error("Use dropIndexes() to drop all indexes"); return this.$run({ dropIndexes: this.$name, index: need(i, "The index") }); }
    dropIndexes(i) { return this.$run({ dropIndexes: this.$name, index: i === undefined ? "*" : i }); }
    $hide(i, h) { return this.$run({ collMod: this.$name, index: typeof i === "string" ? { name: i, hidden: h } : { keyPattern: i, hidden: h } }); }
    hideIndex(i) { return this.$hide(i, true); }
    unhideIndex(i) { return this.$hide(i, false); }
    totalIndexSize() { return this.stats().totalIndexSize; }

    drop() {
      if (!this.exists()) return false;
      this.$run({ drop: this.$name });
      return true;
    }
    exists() { return this.$database.getCollectionInfos({ name: this.$name })[0] || null; }
    renameCollection(to, dropTarget) {
      return $.run("admin", { renameCollection: this.getFullName(), to: this.$database.$name + "." + to, dropTarget: !!dropTarget });
    }
    stats(o) { return this.$run({ collStats: this.$name, scale: (typeof o === "number" ? o : o && o.scale) || 1 }); }
    dataSize() { return this.stats().size; }
    storageSize() { return this.stats().storageSize; }
    totalSize() { const s = this.stats(); return Number(s.storageSize) + Number(s.totalIndexSize); }
    isCapped() { return !!this.stats().capped; }
    validate(o) { return this.$run(Object.assign({ validate: this.$name }, o === true ? { full: true } : o)); }
    convertToCapped(size) { return this.$run({ convertToCapped: this.$name, size }); }
    latencyStats(o) { return this.aggregate([{ $collStats: { latencyStats: o || {} } }]).toArray(); }
    explain(v) {
      const verbosity = v === undefined || v === true ? "queryPlanner" : v, run = (cmd) => this.$run({ explain: cmd, verbosity });
      const name = this.$name;
      return {
        find: (f, p) => { const c = this.find(f, p); hidden(c, "explain", () => run(c.$make(c.$o))); hidden(c, "$explain", true); return c; },
        aggregate: (p, o) => this.aggregate(p, o).explain(verbosity),
        count: (q) => run({ count: name, query: q || {} }),
        distinct: (key, q) => run({ distinct: name, key, query: q || {} }),
        update: (q, u, o) => run({ update: name, updates: [{ q, u, multi: !!(o && o.multi), upsert: !!(o && o.upsert) }] }),
        remove: (q, o) => run({ delete: name, deletes: [{ q, limit: o && o.justOne ? 1 : 0 }] }),
        findAndModify: (o) => run(Object.assign({ findAndModify: name }, o)),
      };
    }
    watch() { throw new Error("dbterm does not support change streams"); }
    mapReduce(map, reduce, options) { return this.$run({ mapReduce: this.$name, map, reduce, ...(options && options.out ? options : { out: { inline: 1 }, ...options }) }); }
  }

  const collections = {
    get(target, key) {
      if (typeof key === "symbol" || key in target || key[0] === "$") return Reflect.get(target, key);
      return target.getCollection(target instanceof Collection ? key : key);
    },
  };

  class Database {
    constructor(name) { hidden(this, "$name", name); }
    getName() { return this.$name; }
    toString() { return this.$name; }
    getCollection(name) {
      if (typeof name !== "string" || name === "") throw new TypeError("The collection needs a name");
      return new Proxy(new Collection(this, name), collections);
    }
    getSiblingDB(name) { return database(name); }
    getSisterDB(name) { return database(name); }
    getMongo() { return { getDBs: () => $.run("admin", { listDatabases: 1 }), getDBNames: () => $.run("admin", { listDatabases: 1, nameOnly: true }).databases.map((d) => d.name), getDB: database,
      startSession() { throw new Error("dbterm does not support sessions and transactions of MongoDB"); } }; }
    runCommand(cmd, o) { return $.run(this.$name, typeof cmd === "string" ? { [cmd]: 1, ...o } : cmd); }
    adminCommand(cmd) { return $.run("admin", typeof cmd === "string" ? { [cmd]: 1 } : cmd); }
    aggregate(pipeline, options) {
      return new Cursor(this.$name, (o) => ({ aggregate: 1, pipeline, cursor: {}, ...options, ...o }));
    }
    getCollectionInfos(filter, options) {
      return new Cursor(this.$name, () => ({ listCollections: 1, filter: filter || {}, ...options })).toArray();
    }
    getCollectionNames() { return this.getCollectionInfos({}, { nameOnly: true }).map((c) => c.name).sort(); }
    createCollection(name, o) { return this.runCommand({ create: name, ...o }); }
    createView(name, on, pipeline, o) { return this.runCommand({ create: name, viewOn: on, pipeline: Array.isArray(pipeline) ? pipeline : [pipeline], ...o }); }
    dropDatabase() { return this.runCommand({ dropDatabase: 1 }); }
    stats(scale) { return this.runCommand({ dbStats: 1, scale: (typeof scale === "number" ? scale : scale && scale.scale) || 1 }); }
    version() { return this.adminCommand("buildInfo").version; }
    serverBuildInfo() { return this.adminCommand("buildInfo"); }
    serverStatus(o) { return this.adminCommand({ serverStatus: 1, ...o }); }
    hostInfo() { return this.adminCommand("hostInfo"); }
    hello() { return this.runCommand("hello"); }
    isMaster() { return this.hello(); }
    listCommands() { return this.runCommand("listCommands"); }
    currentOp(o) { return { inprog: new Database("admin").aggregate([{ $currentOp: o === true ? { allUsers: true, idleConnections: true } : {} }]).toArray(), ok: 1 }; }
    killOp(op) { return this.adminCommand({ killOp: 1, op }); }
    getProfilingStatus() { return this.runCommand({ profile: -1 }); }
    setProfilingLevel(level, o) { return this.runCommand({ profile: level, ...(typeof o === "number" ? { slowms: o } : o) }); }
    getUsers(o) { return this.runCommand({ usersInfo: 1, ...o }); }
    getUser(name, o) { return this.runCommand({ usersInfo: name, ...o }).users[0] || null; }
    createUser(u) { const o = own(u), name = o.user; delete o.user; if (!o.roles) o.roles = []; return this.runCommand({ createUser: name, ...o }); }
    updateUser(name, o) { return this.runCommand({ updateUser: name, ...o }); }
    changeUserPassword(name, pwd) { return this.runCommand({ updateUser: name, pwd }); }
    dropUser(name) { return this.runCommand({ dropUser: name }); }
    grantRolesToUser(name, roles) { return this.runCommand({ grantRolesToUser: name, roles }); }
    revokeRolesFromUser(name, roles) { return this.runCommand({ revokeRolesFromUser: name, roles }); }
    getRoles(o) { return this.runCommand({ rolesInfo: 1, ...o }); }
    getRole(name, o) { return this.runCommand({ rolesInfo: name, ...o }).roles[0] || null; }
    createRole(r) { const o = own(r), name = o.role; delete o.role; return this.runCommand({ createRole: name, ...o }); }
    dropRole(name) { return this.runCommand({ dropRole: name }); }
  }
  const database = (name) => {
    if (typeof name !== "string" || !name) throw new TypeError("The database needs a name");
    return new Proxy(new Database(name), collections);
  };

  $.use = (name) => { global.db = database(name); };
  $.isCursor = (v) => v instanceof Cursor;
  $.isName = (v) => v instanceof Collection || v instanceof Database;
  $.raw = (c) => (c.$explain ? c.explain() : c.$f ? c.toArray() : c.$cursor());

  global.use = (name) => { $.use(name); return "switched to db " + name; };
  global.show = (what) => {
    const db = global.db;
    switch (what) {
      case "dbs": case "databases":
        return $.run("admin", { listDatabases: 1 }).databases.map((d) => ({ name: d.name, size: d.sizeOnDisk, empty: d.empty }));
      case "collections": case "tables": return db.getCollectionInfos().map((c) => ({ name: c.name, type: c.type }));
      case "users": return db.getUsers().users;
      case "roles": return db.getRoles({ showBuiltinRoles: true }).roles;
      case "profile": return db.getCollection("system.profile").find().sort({ ts: -1 }).limit(5).toArray();
      case "logs": return $.run("admin", { getLog: "*" }).names;
    }
    throw new Error("Use: show dbs, collections, users, roles, profile or logs");
  };
  global.print = (...a) => $.print(a.map((v) => (typeof v === "string" ? v : $.format(v))).join(" "));
  global.printjson = (...a) => global.print(...a);
  global.console = { log: global.print, info: global.print, warn: global.print, error: global.print, debug: global.print };
  global.tojson = (v) => $.format(v);
  global.version = () => global.db.version();
  global.EJSON = { stringify: (v, r, space) => { const o = [r, space].find((x) => isObject(x)); return $.ejson(v, !!(o && o.relaxed === false), !!(space && !isObject(space)) || typeof r === "number"); }, parse: (s) => $.parse(s) };
})(this, $);
