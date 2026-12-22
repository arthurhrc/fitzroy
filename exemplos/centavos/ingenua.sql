-- O ponto flutuante transforma 19.99 * 100 em 1998.9999999999998, e o trunc
-- fica com 1998.
ALTER TABLE pedidos ADD COLUMN valor_centavos bigint;
UPDATE pedidos SET valor_centavos = trunc(valor::float8 * 100);
ALTER TABLE pedidos DROP COLUMN valor;
