// Optional test dependency. Run from the repository root with @electric-sql/pglite installed.
import {createRequire} from 'node:module'
const {PGlite}=createRequire(import.meta.url)('@electric-sql/pglite')
import fs from 'node:fs'
import assert from 'node:assert/strict'
const db=new PGlite()
const sql=fs.readFileSync('internal/control/search.go','utf8').split('`')
const own=sql.find(x=>x.startsWith("SELECT 'rule'"))
const admin=sql.find(x=>x.includes("SELECT 'node'"))
await db.exec(`
CREATE TABLE users(id bigint primary key, username text);
CREATE TABLE nodes(id bigint primary key, name text, public_address text);
CREATE TABLE node_tls_inbounds(id bigint primary key,port integer);
CREATE TABLE rules(id bigint primary key,user_id bigint,name text,listen_port integer,tls_inbound_id bigint,tls_inbound_port integer,targets jsonb,sni_names jsonb);
INSERT INTO users VALUES (1,'alice'),(2,'bob');
INSERT INTO nodes VALUES(1,'Tokyo','node.example');
INSERT INTO node_tls_inbounds VALUES(7,8920);
INSERT INTO rules VALUES(1,1,'first',0,7,NULL,'["dest.example"]','["a.example"]'),(2,2,'second',0,NULL,8920,'[]','["b.example"]'),(3,1,'third',443,NULL,NULL,'[]','[]');
`)
for(const [term,uid,ids] of [['8920',1,[1]],['8920',2,[2]],['443',1,[3]],['B.EXAMPLE',1,[]],['a.example',1,[1]],['dest.example',1,[1]],['%%',1,[]]]){
 const result=await db.query(own,[term,uid]);assert.deepEqual(result.rows.map(r=>r.id),ids)
}
for(const [term,count] of [['8920',2],['alice',1],['node.example',1],['b.example',1]])assert.equal((await db.query(admin,[term])).rows.length,count)
console.log('PASS 11 PostgreSQL WASM search cases')
await db.close()
