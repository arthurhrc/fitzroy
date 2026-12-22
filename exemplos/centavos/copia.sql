--
-- PostgreSQL database dump
--
-- Dados fictícios, no formato que o pg_dump gera. O bloco do fim só dá volume.
--

SET statement_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);

CREATE TYPE public.situacao AS ENUM ('aberto', 'pago', 'cancelado');

ALTER TYPE public.situacao OWNER TO loja;

CREATE TABLE public.clientes (
    id integer NOT NULL,
    nome text NOT NULL
);

ALTER TABLE public.clientes OWNER TO loja;

CREATE TABLE public.pedidos (
    id integer NOT NULL,
    cliente_id integer NOT NULL,
    valor numeric(10,2) NOT NULL,
    situacao public.situacao DEFAULT 'aberto'::public.situacao NOT NULL,
    criado_em timestamp with time zone NOT NULL
);

ALTER TABLE public.pedidos OWNER TO loja;

COPY public.clientes (id, nome) FROM stdin;
1	Padaria Aurora
2	Oficina do Tonho
3	Livraria Maré; filial
\.

COPY public.pedidos (id, cliente_id, valor, situacao, criado_em) FROM stdin;
1	1	10.00	pago	2026-03-02 09:15:00+00
2	1	19.99	pago	2026-03-02 10:40:00+00
3	2	0.29	aberto	2026-03-03 14:05:00+00
4	3	250.50	pago	2026-03-04 08:30:00+00
5	2	4.35	cancelado	2026-03-04 16:20:00+00
6	3	1200.00	pago	2026-03-05 11:00:00+00
\.

INSERT INTO public.pedidos
SELECT n, 1 + n % 3, n % 500, 'pago', '2026-01-01 00:00:00+00'::timestamptz + n * interval '1 minute'
FROM generate_series(7, 200000) AS n;

ALTER TABLE ONLY public.clientes
    ADD CONSTRAINT clientes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.pedidos
    ADD CONSTRAINT pedidos_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.pedidos
    ADD CONSTRAINT pedidos_cliente_id_fkey FOREIGN KEY (cliente_id) REFERENCES public.clientes(id);

--
-- PostgreSQL database dump complete
--
